package dataset

import (
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// FlowRow has the fields and Parquet types of VPC Flow Logs delivered to S3
// in Parquet format (default fields plus the common custom fields).
type FlowRow struct {
	Version       int32  `parquet:"version"`
	AccountID     string `parquet:"account_id,dict"`
	InterfaceID   string `parquet:"interface_id,dict"`
	SrcAddr       string `parquet:"srcaddr"`
	DstAddr       string `parquet:"dstaddr"`
	SrcPort       int32  `parquet:"srcport"`
	DstPort       int32  `parquet:"dstport"`
	Protocol      int32  `parquet:"protocol"`
	Packets       int64  `parquet:"packets"`
	Bytes         int64  `parquet:"bytes"`
	Start         int64  `parquet:"start"`
	End           int64  `parquet:"end"`
	Action        string `parquet:"action,dict"`
	LogStatus     string `parquet:"log_status,dict"`
	VpcID         string `parquet:"vpc_id,dict"`
	SubnetID      string `parquet:"subnet_id,dict"`
	InstanceID    string `parquet:"instance_id,dict"`
	TCPFlags      int32  `parquet:"tcp_flags"`
	Type          string `parquet:"type,dict"`
	PktSrcAddr    string `parquet:"pkt_srcaddr"`
	PktDstAddr    string `parquet:"pkt_dstaddr"`
	Region        string `parquet:"region,dict"`
	AzID          string `parquet:"az_id,dict"`
	FlowDirection string `parquet:"flow_direction,dict"`
	TrafficPath   int32  `parquet:"traffic_path"`
}

// FlowConfig sizes one day of flow records.
type FlowConfig struct {
	Accounts             int
	InterfacesPerAccount int
	Records              int
	Day                  time.Time // UTC midnight
	Seed                 uint64
}

type eni struct {
	account, id, vpc, subnet, instance, addr, az string
}

// GenerateFlow emits cfg.Records flow records spread over one day.
func GenerateFlow(cfg FlowConfig, emit func(*FlowRow) error) error {
	rng := rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0xd1b54a32d192ed03))
	azs := []string{"apse1-az1", "apse1-az2", "apse1-az3"}
	enis := make([]eni, 0, cfg.Accounts*cfg.InterfacesPerAccount)
	for a := range cfg.Accounts {
		acc := fmt.Sprintf("%012d", 210000000100+a*1013)
		if a == 0 {
			acc = "210000000000"
		}
		for i := range cfg.InterfacesPerAccount {
			vpc := i % 2
			enis = append(enis, eni{
				account:  acc,
				id:       fmt.Sprintf("eni-%017x", rng.Uint64()&0x1ffffffffffffff),
				vpc:      fmt.Sprintf("vpc-%08x%02d", a, vpc),
				subnet:   fmt.Sprintf("subnet-%08x%02d", a, i%6),
				instance: fmt.Sprintf("i-%017x", rng.Uint64()&0x1ffffffffffffff),
				addr:     fmt.Sprintf("10.%d.%d.%d", a%250, 16*vpc+i%16, 10+i%240),
				az:       azs[i%len(azs)],
			})
		}
	}
	publics := make([]string, 5000)
	for i := range publics {
		publics[i] = fmt.Sprintf("%d.%d.%d.%d", 3+rng.IntN(200), rng.IntN(256), rng.IntN(256), 1+rng.IntN(254))
	}
	dayStart := cfg.Day.UTC().Unix()
	row := FlowRow{Version: 5, LogStatus: "OK", Type: "IPv4", Region: "ap-southeast-1"}
	for range cfg.Records {
		e := &enis[rng.IntN(len(enis))]
		row.AccountID = e.account
		row.InterfaceID = e.id
		row.VpcID = e.vpc
		row.SubnetID = e.subnet
		row.InstanceID = e.instance
		row.AzID = e.az
		var peer string
		switch p := rng.Float64(); {
		case p < 0.55: // same VPC
			peer = fmt.Sprintf("10.%s.%d.%d", e.addr[3:indexDot(e.addr, 3)], rng.IntN(32), 10+rng.IntN(240))
			row.TrafficPath = 1
		case p < 0.65: // another private network
			peer = fmt.Sprintf("172.%d.%d.%d", 16+rng.IntN(16), rng.IntN(256), 1+rng.IntN(254))
			row.TrafficPath = 5
		default:
			peer = publics[rng.IntN(len(publics))]
			row.TrafficPath = 8
		}
		if rng.Float64() < 0.5 {
			row.FlowDirection = "egress"
			row.SrcAddr, row.DstAddr = e.addr, peer
			row.SrcPort, row.DstPort = int32(32768+rng.IntN(28000)), wellKnownPort(rng)
		} else {
			row.FlowDirection = "ingress"
			row.SrcAddr, row.DstAddr = peer, e.addr
			row.SrcPort, row.DstPort = wellKnownPort(rng), int32(32768+rng.IntN(28000))
		}
		row.PktSrcAddr, row.PktDstAddr = row.SrcAddr, row.DstAddr
		if rng.Float64() < 0.9 {
			row.Protocol, row.TCPFlags = 6, int32([]int{2, 3, 18, 19}[rng.IntN(4)])
		} else {
			row.Protocol, row.TCPFlags = 17, 0
		}
		row.Packets = 1 + int64(math.Exp(rng.NormFloat64()*1.5+3))
		row.Bytes = row.Packets * int64(60+rng.IntN(1400))
		row.Start = dayStart + int64(rng.IntN(86400-60))
		row.End = row.Start + 60
		if rng.Float64() < 0.03 {
			row.Action = "REJECT"
		} else {
			row.Action = "ACCEPT"
		}
		if err := emit(&row); err != nil {
			return err
		}
	}
	return nil
}

func indexDot(s string, from int) int {
	for i := from; i < len(s); i++ {
		if s[i] == '.' {
			return i
		}
	}
	return len(s)
}

func wellKnownPort(rng *rand.Rand) int32 {
	ports := []int32{443, 443, 443, 80, 5432, 6379, 53, 8080, 9092, 22}
	return ports[rng.IntN(len(ports))]
}
