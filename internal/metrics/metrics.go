// Package metrics keeps the server's history: every 15 s it samples CPU,
// memory, load, disks, disk and network throughput, and CPU and memory per
// service. An Intake on the main server takes the samples of every server,
// its own included: it stores them in SQLite (about a day as taken, 30 days
// as 5-minute averages), and raises alerts on full disks, high CPU or memory
// and containers that keep restarting.
package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const (
	Interval  = 15 * time.Second
	bucket    = 5 * time.Minute
	keepRaw   = 26 * time.Hour
	keepAvg   = 31 * 24 * time.Hour
	resRaw    = 15
	resAvg    = 300
	maxPoints = 360
)

// Sample is the server at one moment. Rates are per second over the time
// since the sample before.
type Sample struct {
	T         int64            `json:"t"`   // unix seconds
	CPU       float64          `json:"cpu"` // percent of all cores
	Load1     float64          `json:"load"`
	MemUsed   uint64           `json:"memUsed"`
	MemTotal  uint64           `json:"memTotal"`
	DiskRead  float64          `json:"diskRead"` // bytes/s
	DiskWrite float64          `json:"diskWrite"`
	NetRx     float64          `json:"netRx"` // bytes/s, all outside interfaces
	NetTx     float64          `json:"netTx"`
	Net       map[string]Rate  `json:"net,omitempty"`   // by interface
	Disks     map[string]Disk  `json:"disks,omitempty"` // by path (data, Docker)
	Services  map[string]Usage `json:"services,omitempty"`
	// Restarting are the services with a container restarting; nil when
	// nobody looked (agents before 2.1, or Docker didn't answer). Averages
	// leave it out.
	Restarting []string `json:"restarting,omitzero"`
	n          int      // samples averaged into this one
}

type Rate struct {
	Rx float64 `json:"rx"`
	Tx float64 `json:"tx"`
}

type Disk struct {
	Used  uint64 `json:"used"`
	Total uint64 `json:"total"`
}

// Usage is a service's containers together.
type Usage struct {
	CPU    float64 `json:"cpu"` // percent of one core
	Memory uint64  `json:"memory"`
}

// Containers is what the engine reports about Boatyard's containers.
type Containers struct {
	Usage      map[string]Usage // by service id
	Restarting []string         // services with a container restarting
}

// Store keeps samples (store.Store).
type Store interface {
	SaveMetric(ctx context.Context, server string, res int, ts time.Time, data []byte) error
	Metrics(ctx context.Context, server string, res int, from, to time.Time) ([][]byte, error)
	PruneMetrics(ctx context.Context, res int, before time.Time) error
}

// Local is the server id of the machine boatyard-server runs on.
const Local = "local"

// Collector samples the machine it runs on and hands the samples to Store:
// an Intake on the main server, the next report on an agent.
type Collector struct {
	Store Store
	// Server is whose samples these are: Local, or a remote server's id
	// when an agent collects them.
	Server     string
	Log        *slog.Logger
	Containers func(context.Context) (Containers, error)
	Disks      func(context.Context) []string
	DiskUsage  func(path string) (free, total uint64, err error)

	proc     procReader
	mu       sync.Mutex
	prev     *counters
	prevAt   time.Time
	latest   *Sample
	acc      []Sample // the current 5-minute bucket
	accStart time.Time
}

// New returns a collector reading /proc.
func New() *Collector { return &Collector{proc: procReader{root: "/proc"}} }

// Run samples every Interval until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	c.prune(ctx)
	for {
		c.Tick(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-prune.C:
			c.prune(ctx)
		case <-t.C:
		}
	}
}

func (c *Collector) prune(ctx context.Context) {
	now := time.Now()
	_ = c.Store.PruneMetrics(ctx, resRaw, now.Add(-keepRaw))
	_ = c.Store.PruneMetrics(ctx, resAvg, now.Add(-keepAvg))
}

// Tick takes one sample at now.
func (c *Collector) Tick(ctx context.Context, now time.Time) {
	s, ok := c.sample(ctx, now)
	if !ok {
		return
	}
	b, _ := json.Marshal(s)
	if err := c.Store.SaveMetric(ctx, c.server(), resRaw, now, b); err != nil && c.Log != nil {
		c.Log.Warn("save metrics", "err", err)
	}
	c.mu.Lock()
	c.latest = &s
	start := now.Truncate(bucket)
	var done []Sample
	if !c.accStart.IsZero() && !start.Equal(c.accStart) {
		done, c.acc = c.acc, nil
	}
	closed := c.accStart
	c.accStart = start
	c.acc = append(c.acc, s)
	c.mu.Unlock()
	if len(done) > 0 {
		avg := average(done)
		avg.T = closed.Unix()
		b, _ := json.Marshal(avg)
		_ = c.Store.SaveMetric(ctx, c.server(), resAvg, closed, b)
	}
}

func (c *Collector) sample(ctx context.Context, now time.Time) (Sample, bool) {
	cur, err := c.proc.read()
	if err != nil {
		return Sample{}, false // not Linux, or no /proc: no host metrics
	}
	c.mu.Lock()
	prev, prevAt := c.prev, c.prevAt
	c.prev, c.prevAt = &cur, now
	c.mu.Unlock()
	if prev == nil {
		return Sample{}, false // rates need two readings
	}
	dt := now.Sub(prevAt).Seconds()
	if dt <= 0 {
		return Sample{}, false
	}
	s := Sample{T: now.Unix(), Load1: cur.load1, MemTotal: cur.memTotal}
	if cur.memTotal > cur.memAvail {
		s.MemUsed = cur.memTotal - cur.memAvail
	}
	if d := float64(cur.cpuTotal - prev.cpuTotal); d > 0 && cur.cpuTotal >= prev.cpuTotal {
		s.CPU = float64(cur.cpuBusy-prev.cpuBusy) / d * 100
	}
	rate := func(a, b uint64) float64 {
		if a < b {
			return 0 // counter reset
		}
		return float64(a-b) / dt
	}
	s.DiskRead, s.DiskWrite = rate(cur.diskRead, prev.diskRead), rate(cur.diskWrite, prev.diskWrite)
	s.Net = map[string]Rate{}
	for name, v := range cur.net {
		p, ok := prev.net[name]
		if !ok {
			continue
		}
		r := Rate{Rx: rate(v[0], p[0]), Tx: rate(v[1], p[1])}
		s.Net[name] = r
		s.NetRx += r.Rx
		s.NetTx += r.Tx
	}
	if c.Disks != nil && c.DiskUsage != nil {
		s.Disks = map[string]Disk{}
		for _, p := range c.Disks(ctx) {
			free, total, err := c.DiskUsage(p)
			if err != nil || total == 0 {
				continue
			}
			d := Disk{Used: total - free, Total: total}
			if sameDisk(s.Disks, d) {
				continue // the same file system under another path
			}
			s.Disks[p] = d
		}
	}
	if c.Containers != nil {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		cs, err := c.Containers(cctx)
		cancel()
		if err == nil {
			s.Services, s.Restarting = cs.Usage, cs.Restarting
		}
	}
	return s, true
}

// sameDisk reports whether d is already there. Its use may have changed a
// little between two looks at it.
func sameDisk(ds map[string]Disk, d Disk) bool {
	const drift = 16 << 20
	for _, x := range ds {
		if x.Total == d.Total && max(x.Used, d.Used)-min(x.Used, d.Used) < drift {
			return true
		}
	}
	return false
}

// average folds samples into one: means of rates and levels, the last disk
// sizes.
func average(ss []Sample) Sample {
	var a Sample
	a.Net, a.Services = map[string]Rate{}, map[string]Usage{}
	n := float64(len(ss))
	svcN := map[string]float64{}
	for _, s := range ss {
		a.CPU += s.CPU / n
		a.Load1 += s.Load1 / n
		a.MemUsed += s.MemUsed / uint64(len(ss))
		a.MemTotal = s.MemTotal
		a.DiskRead += s.DiskRead / n
		a.DiskWrite += s.DiskWrite / n
		a.NetRx += s.NetRx / n
		a.NetTx += s.NetTx / n
		for k, v := range s.Net {
			r := a.Net[k]
			r.Rx += v.Rx / n
			r.Tx += v.Tx / n
			a.Net[k] = r
		}
		if len(s.Disks) > 0 {
			a.Disks = s.Disks
		}
		for k, v := range s.Services {
			u := a.Services[k]
			u.CPU += v.CPU
			u.Memory += v.Memory
			a.Services[k] = u
			svcN[k]++
		}
	}
	for k, u := range a.Services {
		u.CPU /= svcN[k]
		u.Memory = uint64(float64(u.Memory) / svcN[k])
		a.Services[k] = u
	}
	a.T = ss[len(ss)-1].T
	a.n = len(ss)
	return a
}

func (c *Collector) server() string {
	if c.Server == "" {
		return Local
	}
	return c.Server
}

// Latest is the newest sample, if any.
func (c *Collector) Latest() *Sample {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest
}

// Ranges the panel offers, and how far back each goes.
var Ranges = map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

// History returns at most maxPoints samples covering the range, averaged
// into equal steps.
func (c *Collector) History(ctx context.Context, rng string, now time.Time) ([]Sample, time.Duration, error) {
	return History(ctx, c.Store, c.server(), rng, now)
}

// History reads a server's samples for a range from st (see Collector.History).
func History(ctx context.Context, st Store, server, rng string, now time.Time) ([]Sample, time.Duration, error) {
	d, ok := Ranges[rng]
	if !ok {
		return nil, 0, fmt.Errorf("range must be one of 1h, 6h, 24h, 7d, 30d")
	}
	res := resRaw
	if d > 24*time.Hour {
		res = resAvg
	}
	rows, err := st.Metrics(ctx, server, res, now.Add(-d), now)
	if err != nil {
		return nil, 0, err
	}
	step := max(d/maxPoints, time.Duration(res)*time.Second)
	out := []Sample{}
	var group []Sample
	var groupStart int64 = -1
	flush := func() {
		if len(group) > 0 {
			a := average(group)
			a.T = groupStart
			out = append(out, a)
		}
		group = nil
	}
	for _, b := range rows {
		var s Sample
		if json.Unmarshal(b, &s) != nil {
			continue
		}
		g := s.T - s.T%int64(step.Seconds())
		if g != groupStart {
			flush()
			groupStart = g
		}
		group = append(group, s)
	}
	flush()
	return out, step, nil
}
