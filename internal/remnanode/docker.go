package remnanode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Docker is a minimal Docker Engine API client over the unix socket.
type Docker struct {
	hc *http.Client
}

func NewDocker(socket string) *Docker {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	return &Docker{hc: &http.Client{Transport: tr, Timeout: 10 * time.Second}}
}

func (d *Docker) do(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	resp, err := d.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(b)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type containerInspect struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	State struct {
		Status    string `json:"Status"`
		StartedAt string `json:"StartedAt"`
		Health    *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	RestartCount int `json:"RestartCount"`
	Config       struct {
		Image string `json:"Image"`
	} `json:"Config"`
}

func (d *Docker) Inspect(ctx context.Context, name string) (*containerInspect, error) {
	var ci containerInspect
	err := d.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", &ci)
	return &ci, err
}

type containerStats struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs  int    `json:"online_cpus"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

func (d *Docker) Stats(ctx context.Context, name string) (*containerStats, error) {
	var cs containerStats
	err := d.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/stats?stream=false&one-shot=true", &cs)
	return &cs, err
}

func (d *Docker) Restart(ctx context.Context, name string) error {
	return d.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(name)+"/restart?t=10", nil)
}

// ContainerNames maps short (12 char) container IDs to names.
func (d *Docker) ContainerNames(ctx context.Context) (map[string]string, error) {
	var list []struct {
		ID    string   `json:"Id"`
		Names []string `json:"Names"`
	}
	if err := d.do(ctx, http.MethodGet, "/containers/json", &list); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(list))
	for _, c := range list {
		if len(c.ID) >= 12 && len(c.Names) > 0 {
			out[c.ID[:12]] = strings.TrimPrefix(c.Names[0], "/")
		}
	}
	return out, nil
}
