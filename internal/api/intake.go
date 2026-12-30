package api

import (
	"context"
	"time"

	"boatyard/internal/alert"
	"boatyard/internal/metrics"
	"boatyard/internal/store"
)

// alertTime is how long the delivery of one alert may take, over all
// channels.
const alertTime = 2 * time.Minute

// newIntake takes the reports of every server, this one included, and
// alerts by the saved settings.
func (s *Server) newIntake() *metrics.Intake {
	return &metrics.Intake{
		Store: s.st,
		Rules: func(ctx context.Context) metrics.Rules {
			if s.alerts == nil {
				return metrics.Rules{}
			}
			c, err := s.alerts.Config(ctx)
			if err != nil {
				return metrics.Rules{}
			}
			return metrics.Rules{DiskFreePercent: c.DiskFreePercent, CPUPercent: c.CPUPercent, MemoryPercent: c.MemoryPercent, Restarts: c.Restarts}
		},
		Services: func(ctx context.Context) map[string]string {
			out := map[string]string{}
			if svcs, err := s.st.Services(ctx, store.ServiceFilter{}); err == nil {
				for _, v := range svcs {
					out[v.ID] = target(v)
				}
			}
			return out
		},
		ServerName: func(ctx context.Context, id string) string {
			r, _ := s.st.RemoteServer(ctx, id)
			return r.Name
		},
		Alert: func(ctx context.Context, a metrics.Alert) {
			if s.alerts == nil {
				return
			}
			// The report that brought it is answered meanwhile.
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), alertTime)
				defer cancel()
				_ = s.alerts.Send(ctx, alert.Alert{Kind: a.Kind, Severity: a.Severity, Title: a.Title, Message: a.Message,
					Link: s.alertLink("/servers/" + a.Server)}, "", 0)
			}()
		},
	}
}
