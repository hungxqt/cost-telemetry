package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// BigQuery is a minimal client of the BigQuery REST API (jobs.query and
// jobs.getQueryResults). Every value is read as text, so NUMERIC costs keep
// all their digits.
type BigQuery struct {
	Endpoint string // https://bigquery.googleapis.com unless overridden in tests
	Project  string // the project that runs and pays for the queries
	Location string
	Token    func(ctx context.Context) (federation.Token, error)
	HTTP     *http.Client
	// MaxBytesBilled makes BigQuery fail a query, at no charge, that would
	// bill more; a dry run checks it first.
	MaxBytesBilled int64
	PageRows       int // rows per page; default 20000
}

// Param is a named query parameter.
type Param struct {
	Name  string
	Type  string // STRING, TIMESTAMP, INT64
	Value string
}

// Stats describes a finished query.
type Stats struct {
	BytesProcessed int64
	BytesBilled    int64
	JobID          string
}

type queryRequest struct {
	Query           string            `json:"query"`
	UseLegacySQL    bool              `json:"useLegacySql"`
	Location        string            `json:"location,omitempty"`
	DryRun          bool              `json:"dryRun,omitempty"`
	MaxResults      int               `json:"maxResults,omitempty"`
	TimeoutMs       int               `json:"timeoutMs,omitempty"`
	MaximumBytes    string            `json:"maximumBytesBilled,omitempty"`
	ParameterMode   string            `json:"parameterMode,omitempty"`
	QueryParameters []queryParamDef   `json:"queryParameters,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
}

type queryParamDef struct {
	Name          string `json:"name"`
	ParameterType struct {
		Type string `json:"type"`
	} `json:"parameterType"`
	ParameterValue struct {
		Value string `json:"value"`
	} `json:"parameterValue"`
}

type queryResponse struct {
	JobComplete  bool `json:"jobComplete"`
	JobReference struct {
		ProjectID string `json:"projectId"`
		JobID     string `json:"jobId"`
		Location  string `json:"location"`
	} `json:"jobReference"`
	Schema struct {
		Fields []struct {
			Name string `json:"name"`
		} `json:"fields"`
	} `json:"schema"`
	Rows []struct {
		F []struct {
			V *string `json:"v"`
		} `json:"f"`
	} `json:"rows"`
	PageToken           string `json:"pageToken"`
	TotalBytesProcessed string `json:"totalBytesProcessed"`
	TotalBytesBilled    string `json:"totalBytesBilled"`
	Error               *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Errors  []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

func (b *BigQuery) endpoint() string {
	if b.Endpoint == "" {
		return "https://bigquery.googleapis.com"
	}
	return strings.TrimRight(b.Endpoint, "/")
}

func (b *BigQuery) send(ctx context.Context, method, rawURL string, body any) (queryResponse, error) {
	var qr queryResponse
	tok, err := b.Token(ctx)
	if err != nil {
		return qr, err
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return qr, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return qr, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Value())
	req.Header.Set("Content-Type", "application/json")
	client := b.HTTP
	if client == nil {
		client = federation.NewHTTPClient(5 * time.Minute)
	}
	resp, err := client.Do(req)
	if err != nil {
		return qr, provider.Wrap(provider.StatusUnavailable, "bigquery_unreachable", err, "bigquery")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return qr, provider.Wrap(provider.StatusUnavailable, "bigquery_read", err, "bigquery")
	}
	if err := json.Unmarshal(raw, &qr); err != nil && resp.StatusCode == http.StatusOK {
		return qr, provider.Wrap(provider.StatusFailed, "bigquery_decode", err, "bigquery: decode response")
	}
	if resp.StatusCode == http.StatusOK && qr.Error == nil {
		return qr, nil
	}
	return qr, bigQueryError(resp.StatusCode, qr)
}

func bigQueryError(status int, qr queryResponse) error {
	msg, reason := "", ""
	if qr.Error != nil {
		msg = qr.Error.Message
		if len(qr.Error.Errors) > 0 {
			reason = qr.Error.Errors[0].Reason
		}
	}
	msg = federation.Redact(msg)
	switch {
	case reason == "bytesBilledLimitExceeded":
		return provider.Errorf(provider.StatusPolicyBlocked, "query_cost_limit", "bigquery: the query would bill more than the source's limit: %s", msg)
	case status == http.StatusUnauthorized || status == http.StatusForbidden || reason == "accessDenied":
		return provider.Errorf(provider.StatusPermissionDenied, "bigquery_denied",
			"bigquery: access denied (%s); grant BigQuery Data Viewer on the FOCUS dataset and BigQuery Job User on the job project", msg)
	case status == http.StatusNotFound || reason == "notFound":
		return provider.Errorf(provider.StatusNotConfigured, "bigquery_not_found", "bigquery: %s", msg)
	case reason == "invalidQuery" || reason == "invalid":
		return provider.Errorf(provider.StatusSchema, "bigquery_schema",
			"bigquery: the query does not match the export's schema (the FOCUS export may have changed): %s", msg)
	case status == http.StatusTooManyRequests || status >= 500 || reason == "rateLimitExceeded" || reason == "backendError":
		return provider.Errorf(provider.StatusUnavailable, "bigquery_unavailable", "bigquery: %d %s", status, msg)
	}
	return provider.Errorf(provider.StatusFailed, "bigquery_error", "bigquery: %d %s %s", status, reason, msg)
}

func (b *BigQuery) request(sql string, params []Param, dry bool) queryRequest {
	r := queryRequest{Query: sql, Location: b.Location, DryRun: dry, ParameterMode: "NAMED",
		Labels: map[string]string{"application": "cost-telemetry"}}
	if !dry {
		r.MaxResults = b.pageRows()
		r.TimeoutMs = 60000
		if b.MaxBytesBilled > 0 {
			r.MaximumBytes = strconv.FormatInt(b.MaxBytesBilled, 10)
		}
	}
	for _, p := range params {
		var d queryParamDef
		d.Name = p.Name
		d.ParameterType.Type = p.Type
		d.ParameterValue.Value = p.Value
		r.QueryParameters = append(r.QueryParameters, d)
	}
	return r
}

func (b *BigQuery) pageRows() int {
	if b.PageRows <= 0 {
		return 20000
	}
	return b.PageRows
}

// DryRun returns the bytes a query would process.
func (b *BigQuery) DryRun(ctx context.Context, sql string, params []Param) (int64, error) {
	qr, err := b.send(ctx, http.MethodPost, b.endpoint()+"/bigquery/v2/projects/"+url.PathEscape(b.Project)+"/queries", b.request(sql, params, true))
	if err != nil {
		return 0, err
	}
	n, _ := strconv.ParseInt(qr.TotalBytesProcessed, 10, 64)
	return n, nil
}

// Query runs sql after a dry run within MaxBytesBilled, and calls fn for
// every page of rows; values are text or nil.
func (b *BigQuery) Query(ctx context.Context, sql string, params []Param, fn func(columns []string, rows [][]*string) error) (Stats, error) {
	var st Stats
	estimate, err := b.DryRun(ctx, sql, params)
	if err != nil {
		return st, err
	}
	if b.MaxBytesBilled > 0 && estimate > b.MaxBytesBilled {
		return st, provider.Errorf(provider.StatusPolicyBlocked, "query_cost_limit",
			"bigquery: the query would process %d bytes, above the source's limit of %d bytes", estimate, b.MaxBytesBilled)
	}
	qr, err := b.send(ctx, http.MethodPost, b.endpoint()+"/bigquery/v2/projects/"+url.PathEscape(b.Project)+"/queries", b.request(sql, params, false))
	if err != nil {
		return st, err
	}
	st.JobID = qr.JobReference.JobID
	deadline := time.Now().Add(30 * time.Minute)
	for page := 0; ; page++ {
		for !qr.JobComplete {
			if time.Now().After(deadline) {
				return st, provider.Errorf(provider.StatusUnavailable, "bigquery_timeout", "bigquery: job %s did not finish in 30 minutes", st.JobID)
			}
			if qr, err = b.results(ctx, qr.JobReference.ProjectID, qr.JobReference.JobID, qr.JobReference.Location, ""); err != nil {
				return st, err
			}
		}
		if page == 0 {
			st.BytesProcessed, _ = strconv.ParseInt(qr.TotalBytesProcessed, 10, 64)
			st.BytesBilled, _ = strconv.ParseInt(qr.TotalBytesBilled, 10, 64)
		}
		cols := make([]string, len(qr.Schema.Fields))
		for i, f := range qr.Schema.Fields {
			cols[i] = f.Name
		}
		rows := make([][]*string, 0, len(qr.Rows))
		for _, r := range qr.Rows {
			vals := make([]*string, len(r.F))
			for i, c := range r.F {
				vals[i] = c.V
			}
			rows = append(rows, vals)
		}
		if len(rows) > 0 {
			if err := fn(cols, rows); err != nil {
				return st, err
			}
		}
		if qr.PageToken == "" {
			return st, nil
		}
		if qr, err = b.results(ctx, qr.JobReference.ProjectID, qr.JobReference.JobID, qr.JobReference.Location, qr.PageToken); err != nil {
			return st, err
		}
		if page > 100000 {
			return st, fmt.Errorf("bigquery: too many pages")
		}
	}
}

func (b *BigQuery) results(ctx context.Context, project, job, location, pageToken string) (queryResponse, error) {
	q := url.Values{"maxResults": {strconv.Itoa(b.pageRows())}, "timeoutMs": {"60000"}}
	if location != "" {
		q.Set("location", location)
	}
	if pageToken != "" {
		q.Set("pageToken", pageToken)
	}
	if project == "" {
		project = b.Project
	}
	return b.send(ctx, http.MethodGet, b.endpoint()+"/bigquery/v2/projects/"+url.PathEscape(project)+"/queries/"+url.PathEscape(job)+"?"+q.Encode(), nil)
}
