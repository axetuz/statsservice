// Package model describes the JSON payload sent to subscribers.
package model

type Snapshot struct {
	NodeID     string            `json:"node_id"`
	Hostname   string            `json:"hostname"`
	Timestamp  int64             `json:"ts"` // unix ms
	IntervalMs int64             `json:"interval_ms"`
	UptimeSec  float64           `json:"uptime_sec"`
	CPU        *CPU              `json:"cpu,omitempty"`
	Memory     *Memory           `json:"memory,omitempty"`
	Disks      []Disk            `json:"disks,omitempty"`
	Network    *Network          `json:"network,omitempty"`
	Peers      *Peers            `json:"peers,omitempty"`
	Processes  []Process         `json:"processes,omitempty"`
	Remnanode  *Remnanode        `json:"remnanode,omitempty"`
	Errors     map[string]string `json:"errors,omitempty"`
}

type CPU struct {
	Cores   int       `json:"cores"`
	Usage   float64   `json:"usage"` // % of all cores
	User    float64   `json:"user"`
	Nice    float64   `json:"nice"`
	System  float64   `json:"system"`
	Idle    float64   `json:"idle"`
	IOWait  float64   `json:"iowait"`
	IRQ     float64   `json:"irq"`
	SoftIRQ float64   `json:"softirq"`
	Steal   float64   `json:"steal"`
	PerCore []float64 `json:"per_core"`
	Load1   float64   `json:"load1"`
	Load5   float64   `json:"load5"`
	Load15  float64   `json:"load15"`
}

type Memory struct {
	Total       uint64  `json:"total"`
	Used        uint64  `json:"used"`
	Free        uint64  `json:"free"`
	Available   uint64  `json:"available"`
	Buffers     uint64  `json:"buffers"`
	Cached      uint64  `json:"cached"`
	UsedPercent float64 `json:"used_percent"`
	SwapTotal   uint64  `json:"swap_total"`
	SwapUsed    uint64  `json:"swap_used"`
}

type Disk struct {
	Path        string  `json:"path"`
	Total       uint64  `json:"total"`
	Used        uint64  `json:"used"`
	Free        uint64  `json:"free"`
	UsedPercent float64 `json:"used_percent"`
	InodesTotal uint64  `json:"inodes_total"`
	InodesFree  uint64  `json:"inodes_free"`
}

type Network struct {
	Total      IfaceStats   `json:"total"`
	Interfaces []IfaceStats `json:"interfaces"`
}

type IfaceStats struct {
	Name      string  `json:"name"`
	RxBytes   uint64  `json:"rx_bytes"`
	TxBytes   uint64  `json:"tx_bytes"`
	RxPackets uint64  `json:"rx_packets"`
	TxPackets uint64  `json:"tx_packets"`
	RxErrors  uint64  `json:"rx_errors"`
	TxErrors  uint64  `json:"tx_errors"`
	RxDropped uint64  `json:"rx_dropped"`
	TxDropped uint64  `json:"tx_dropped"`
	RxBps     float64 `json:"rx_bps"` // bytes per second
	TxBps     float64 `json:"tx_bps"`
	RxPps     float64 `json:"rx_pps"`
	TxPps     float64 `json:"tx_pps"`
}

type Peers struct {
	Source  string `json:"source"` // "sniffer" | "connections"
	Count   int    `json:"count"`  // total tracked IPs (before PEERS_LIMIT)
	Dropped uint64 `json:"kernel_dropped,omitempty"`
	List    []Peer `json:"list"`
}

// Peer is a remote IP that talks to this node.
type Peer struct {
	IP          string   `json:"ip"`
	RxBytes     uint64   `json:"rx_bytes"` // from peer to node, since tracking started
	TxBytes     uint64   `json:"tx_bytes"` // from node to peer
	RxBps       float64  `json:"rx_bps"`
	TxBps       float64  `json:"tx_bps"`
	RxPps       float64  `json:"rx_pps"`
	TxPps       float64  `json:"tx_pps"`
	Connections int      `json:"connections"` // established TCP sockets
	FirstSeen   int64    `json:"first_seen"`
	LastSeen    int64    `json:"last_seen"`
	Users       []string `json:"users,omitempty"` // remnanode users seen from this IP
}

type Process struct {
	PID        int     `json:"pid"`
	Name       string  `json:"name"`
	Cmdline    string  `json:"cmdline,omitempty"`
	Container  string  `json:"container,omitempty"`
	Threads    int     `json:"threads"`
	CPU        float64 `json:"cpu"`      // % of one core (can be > 100)
	CPUTotal   float64 `json:"cpu_norm"` // % of all cores
	RSS        uint64  `json:"rss"`
	MemPercent float64 `json:"mem_percent"`
}

type Remnanode struct {
	Container *Container `json:"container,omitempty"`
	Xray      *Xray      `json:"xray,omitempty"`
	Errors    []string   `json:"errors,omitempty"`
}

type Container struct {
	Name         string  `json:"name"`
	ID           string  `json:"id"`
	Image        string  `json:"image"`
	State        string  `json:"state"`
	Health       string  `json:"health,omitempty"`
	StartedAt    string  `json:"started_at"`
	RestartCount int     `json:"restart_count"`
	CPU          float64 `json:"cpu"`
	MemUsage     uint64  `json:"mem_usage"`
	MemLimit     uint64  `json:"mem_limit"`
}

type Xray struct {
	APIAvailable bool       `json:"api_available"`
	OnlineUsers  int        `json:"online_users"`
	Users        []UserStat `json:"users"`
	Sys          *XraySys   `json:"sys,omitempty"`
}

type XraySys struct {
	Uptime       uint32 `json:"uptime"`
	NumGoroutine uint32 `json:"goroutines"`
	Alloc        uint64 `json:"alloc"`
	Sys          uint64 `json:"sys"`
}

type UserStat struct {
	User        string   `json:"user"`
	Online      bool     `json:"online"`
	Uplink      uint64   `json:"uplink"`   // bytes since statsservice start
	Downlink    uint64   `json:"downlink"` // bytes since statsservice start
	UplinkBps   float64  `json:"uplink_bps"`
	DownlinkBps float64  `json:"downlink_bps"`
	IPs         []UserIP `json:"ips,omitempty"`
}

type UserIP struct {
	IP       string  `json:"ip"`
	LastSeen int64   `json:"last_seen"`
	Source   string  `json:"source"` // "xray" | "accesslog"
	RxBytes  uint64  `json:"rx_bytes"`
	TxBytes  uint64  `json:"tx_bytes"`
	RxBps    float64 `json:"rx_bps"`
	TxBps    float64 `json:"tx_bps"`
}
