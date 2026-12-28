// Command loadtest sends a constant rate of read requests to the API and
// reports latency percentiles per endpoint against NFR-PERF (p95 of read
// requests at most 500 ms). It is a development tool; it is not shipped in
// any image.
//
//	go run ./tools/loadtest -base http://localhost:8080 -month 2026-11 -rate 20 -duration 60s
//
// Against a real cell, sign in first and pass the session cookie value in
// CT_LOADTEST_SESSION; a host other than localhost also needs -yes.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

type request struct {
	Name   string
	Method string
	Path   string
	Body   string
	Weight int
}

// scenario is the read mix of the SPA: overview and explorer dominate.
func scenario(month time.Time) []request {
	m := month.Format("2006-01")
	start := month.AddDate(0, -2, 0).Format("2006-01-02")
	end := month.AddDate(0, 1, 0).Format("2006-01-02")
	return []request{
		{"overview", http.MethodGet, "/api/v1/cost/overview?month=" + m, "", 30},
		{"query_by_service", http.MethodPost, "/api/v1/cost/query",
			fmt.Sprintf(`{"metric":"effective_cost","start":%q,"end":%q,"granularity":"day","group_by":["service"]}`, start, end), 20},
		{"query_by_account_month", http.MethodPost, "/api/v1/cost/query",
			fmt.Sprintf(`{"metric":"billed_cost","start":%q,"end":%q,"granularity":"month","group_by":["account"],"limit":20}`,
				month.AddDate(-1, 0, 0).Format("2006-01-02"), end), 10},
		{"dimension_values", http.MethodGet, "/api/v1/cost/dimensions/service/values?start=" + start + "&end=" + end, "", 10},
		{"anomalies", http.MethodGet, "/api/v1/anomalies?from=" + start, "", 8},
		{"budget_status", http.MethodGet, "/api/v1/budgets/status?month=" + m, "", 8},
		{"findings", http.MethodGet, "/api/v1/optimization/findings", "", 6},
		{"chargeback_period", http.MethodGet, "/api/v1/chargeback/periods/" + m, "", 4},
		{"reports", http.MethodGet, "/api/v1/reports", "", 4},
	}
}

// Stats summarizes one endpoint, or every request when Name is "all".
type Stats struct {
	Name     string         `json:"name"`
	Requests int            `json:"requests"`
	Errors   int            `json:"errors"`
	Statuses map[string]int `json:"statuses"`
	P50ms    int64          `json:"p50_ms"`
	P95ms    int64          `json:"p95_ms"`
	P99ms    int64          `json:"p99_ms"`
	MaxMs    int64          `json:"max_ms"`
}

// Report is the result of a run.
type Report struct {
	Base        string    `json:"base"`
	Started     time.Time `json:"started"`
	DurationSec int64     `json:"duration_seconds"`
	RatePerSec  int       `json:"rate_per_second"`
	Dropped     int       `json:"dropped"` // arrivals with every worker busy
	ThresholdMs int64     `json:"p95_threshold_ms"`
	Passed      bool      `json:"passed"`
	Endpoints   []Stats   `json:"endpoints"`
	All         Stats     `json:"all"`
}

type sample struct {
	name    string
	status  string
	latency time.Duration
	failed  bool
}

func percentile(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := (len(sorted)*p + 99) / 100
	return sorted[min(max(i-1, 0), len(sorted)-1)]
}

func summarize(name string, samples []sample) Stats {
	st := Stats{Name: name, Statuses: map[string]int{}}
	lat := make([]time.Duration, 0, len(samples))
	for _, s := range samples {
		st.Requests++
		st.Statuses[s.status]++
		if s.failed {
			st.Errors++
		}
		lat = append(lat, s.latency)
	}
	slices.Sort(lat)
	st.P50ms = percentile(lat, 50).Milliseconds()
	st.P95ms = percentile(lat, 95).Milliseconds()
	st.P99ms = percentile(lat, 99).Milliseconds()
	if len(lat) > 0 {
		st.MaxMs = lat[len(lat)-1].Milliseconds()
	}
	return st
}

func local(base *url.URL) bool {
	h := base.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "loadtest:", err)
		os.Exit(1)
	}
}

func run() error {
	baseFlag := flag.String("base", "http://localhost:8080", "API base URL")
	monthFlag := flag.String("month", time.Now().UTC().AddDate(0, -1, 0).Format("2006-01"), "billing month with data, YYYY-MM")
	rate := flag.Int("rate", 20, "requests per second (constant arrival rate)")
	duration := flag.Duration("duration", time.Minute, "test duration")
	workers := flag.Int("workers", 64, "concurrent requests at most")
	threshold := flag.Duration("p95", 500*time.Millisecond, "p95 latency limit (NFR-PERF)")
	maxErrors := flag.Int("max-error-permille", 10, "largest accepted share of failed requests, per mille")
	out := flag.String("out", "", "write the JSON report to this file")
	yes := flag.Bool("yes", false, "confirm a target other than localhost")
	flag.Parse()

	base, err := url.Parse(*baseFlag)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") {
		return fmt.Errorf("-base must be an http(s) URL")
	}
	if !local(base) && !*yes {
		return fmt.Errorf("%s is not localhost: pass -yes to confirm that this cell may be loaded", base.Host)
	}
	if base.Scheme == "http" && !local(base) {
		return errors.New("plain http is only allowed for localhost")
	}
	month, err := time.Parse("2006-01", *monthFlag)
	if err != nil {
		return fmt.Errorf("-month must be YYYY-MM")
	}
	if *rate < 1 || *rate > 2000 || *workers < 1 {
		return errors.New("-rate must be 1-2000 and -workers positive")
	}
	session := os.Getenv("CT_LOADTEST_SESSION")

	mix := scenario(month)
	var wheel []request
	for _, r := range mix {
		for range r.Weight {
			wheel = append(wheel, r)
		}
	}
	// A fixed shuffle mixes the endpoints evenly over time and between runs.
	rand.New(rand.NewPCG(1, 2)).Shuffle( //nolint:gosec // G404: a reproducible order of requests, not a secret
		len(wheel), func(i, j int) { wheel[i], wheel[j] = wheel[j], wheel[i] })
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *workers}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()

	do := func(r request) sample {
		req, err := http.NewRequestWithContext(context.WithoutCancel(ctx), r.Method, strings.TrimRight(base.String(), "/")+r.Path,
			bytes.NewBufferString(r.Body))
		if err != nil {
			return sample{name: r.Name, status: "error", failed: true}
		}
		if r.Body != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CT-Request", "1")
		}
		if session != "" {
			req.Header.Set("Cookie", "ct_session="+session)
		}
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return sample{name: r.Name, status: "transport", latency: time.Since(start), failed: true}
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return sample{name: r.Name, status: fmt.Sprint(resp.StatusCode), latency: time.Since(start), failed: resp.StatusCode >= 400}
	}

	var mu sync.Mutex
	var samples []sample
	slots := make(chan struct{}, *workers)
	var wg sync.WaitGroup
	dropped := 0
	started := time.Now().UTC()
	tick := time.NewTicker(time.Second / time.Duration(*rate))
	defer tick.Stop()
	n := 0
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-tick.C:
			r := wheel[n%len(wheel)]
			n++
			select {
			case slots <- struct{}{}:
			default:
				dropped++
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				s := do(r)
				<-slots
				mu.Lock()
				samples = append(samples, s)
				mu.Unlock()
			}()
		}
	}
	wg.Wait()

	rep := Report{Base: base.String(), Started: started, DurationSec: int64(time.Since(started) / time.Second), RatePerSec: *rate,
		Dropped: dropped, ThresholdMs: threshold.Milliseconds()}
	by := map[string][]sample{}
	for _, s := range samples {
		by[s.name] = append(by[s.name], s)
	}
	names := make([]string, 0, len(by))
	for k := range by {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		rep.Endpoints = append(rep.Endpoints, summarize(k, by[k]))
	}
	rep.All = summarize("all", samples)
	rep.Passed = rep.All.Requests > 0 && rep.All.P95ms <= rep.ThresholdMs && rep.All.Errors*1000 <= rep.All.Requests**maxErrors && dropped == 0

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	_, _ = fmt.Fprintln(w, "endpoint\trequests\terrors\tp50 ms\tp95 ms\tp99 ms\tmax ms\t")
	for _, s := range append(rep.Endpoints, rep.All) {
		_, _ = fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t\n", s.Name, s.Requests, s.Errors, s.P50ms, s.P95ms, s.P99ms, s.MaxMs)
	}
	_ = w.Flush()
	_, _ = fmt.Fprintf(os.Stdout, "statuses %v, dropped %d, p95 limit %d ms: passed=%v\n", rep.All.Statuses, dropped, rep.ThresholdMs, rep.Passed)
	if *out != "" {
		raw, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*out, raw, 0o600); err != nil {
			return err
		}
	}
	if !rep.Passed {
		os.Exit(2)
	}
	return nil
}
