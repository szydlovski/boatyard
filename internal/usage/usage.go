// Package usage reads what Boatyard's containers use from a server's Docker.
// The main server and every agent read their own the same way.
package usage

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"boatyard/internal/mesh"
	"boatyard/internal/metrics"
)

// Container is one sample of a container's resource use. Counters (block
// and network I/O) are totals since the container started; the panel turns
// consecutive samples into rates.
type Container struct {
	Name       string  `json:"name"`
	Service    string  `json:"service,omitempty"` // compose service
	Running    bool    `json:"running"`
	CPU        float64 `json:"cpu"` // percent of one core
	CPUs       int     `json:"cpus"`
	Memory     uint64  `json:"memory"`
	MemLimit   uint64  `json:"memLimit"`
	BlockRead  uint64  `json:"blockRead"`
	BlockWrite uint64  `json:"blockWrite"`
	NetRx      uint64  `json:"netRx"`
	NetTx      uint64  `json:"netTx"`
	Pids       uint64  `json:"pids"`
}

// Sampler remembers each container's CPU counters. The use is the
// difference of two samples, and Docker takes a second or two when it has to
// make both.
type Sampler struct {
	mu  sync.Mutex
	was map[string]cpuSample
}

type cpuSample struct {
	at  time.Time
	cpu container.CPUStats
	use float64 // as it was worked out with it
}

const (
	sampleMin = time.Second     // closer together they say little
	sampleMax = 2 * time.Minute // the average of a longer time isn't "now"
)

// Read fills o with what a container uses now, and reports whether Docker
// said so.
func (m *Sampler) Read(ctx context.Context, dc *client.Client, id string, o *Container) bool {
	m.mu.Lock()
	was, ok := m.was[id]
	m.mu.Unlock()
	ok = ok && time.Since(was.at) < sampleMax
	res, err := dc.ContainerStats(ctx, id, client.ContainerStatsOptions{IncludePreviousSample: !ok})
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var st container.StatsResponse
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		return false
	}
	if ok {
		st.PreCPUStats = was.cpu
	}
	fill(o, &st)
	if ok && time.Since(was.at) < sampleMin {
		o.CPU = was.use
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.was == nil {
		m.was = map[string]cpuSample{}
	}
	for id, s := range m.was {
		if time.Since(s.at) > sampleMax {
			delete(m.was, id)
		}
	}
	m.was[id] = cpuSample{time.Now(), st.CPUStats, o.CPU}
	return true
}

func fill(o *Container, st *container.StatsResponse) {
	cpus := st.CPUStats.OnlineCPUs
	if cpus == 0 {
		cpus = uint32(len(st.CPUStats.CPUUsage.PercpuUsage))
	}
	o.CPUs = int(cpus)
	cpuDelta := float64(st.CPUStats.CPUUsage.TotalUsage) - float64(st.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(st.CPUStats.SystemUsage) - float64(st.PreCPUStats.SystemUsage)
	if cpuDelta > 0 && sysDelta > 0 {
		o.CPU = cpuDelta / sysDelta * float64(cpus) * 100
	}
	// Like `docker stats`: page cache isn't the app's memory.
	mem := st.MemoryStats.Usage
	if v, ok := st.MemoryStats.Stats["inactive_file"]; ok && v < mem {
		mem -= v
	} else if v, ok := st.MemoryStats.Stats["total_inactive_file"]; ok && v < mem {
		mem -= v
	}
	o.Memory, o.MemLimit = mem, st.MemoryStats.Limit
	for _, b := range st.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(b.Op) {
		case "read":
			o.BlockRead += b.Value
		case "write":
			o.BlockWrite += b.Value
		}
	}
	for _, n := range st.Networks {
		o.NetRx += n.RxBytes
		o.NetTx += n.TxBytes
	}
	o.Pids = st.PidsStats.Current
}

// List reads a server's Boatyard containers, running or not.
func List(ctx context.Context, dc *client.Client) ([]container.Summary, error) {
	res, err := dc.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: make(client.Filters).Add("label", mesh.ServiceLabel),
	})
	return res.Items, err
}

// Services samples every running container of a list once, summed per
// service, and names the services that have a container restarting.
func (m *Sampler) Services(ctx context.Context, dc *client.Client, list []container.Summary) metrics.Containers {
	out := metrics.Containers{Usage: map[string]metrics.Usage{}, Restarting: []string{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range list {
		id := c.Labels[mesh.ServiceLabel]
		if c.State == container.StateRestarting && !slices.Contains(out.Restarting, id) {
			out.Restarting = append(out.Restarting, id)
		}
		if c.State != container.StateRunning {
			continue
		}
		wg.Add(1)
		go func(id, cid string) {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			var cs Container
			if !m.Read(sctx, dc, cid, &cs) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			u := out.Usage[id]
			u.CPU += cs.CPU
			u.Memory += cs.Memory
			out.Usage[id] = u
		}(id, c.ID)
	}
	wg.Wait()
	return out
}
