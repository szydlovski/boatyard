package api

import (
	"io"
	"net/http"

	"boatyard/internal/alert"
)

func (s *Server) alertsOff() error {
	if s.alerts == nil {
		return errf(503, "alerts_unavailable", "", "notifications are not available on this server")
	}
	return nil
}

func (s *Server) writeAlerts(w http.ResponseWriter, r *http.Request, c alert.Config) error {
	v, err := s.alerts.View(r.Context(), c)
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

// getAlerts: GET /api/v1/system/alerts
func (s *Server) getAlerts(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	c, err := s.alerts.Config(r.Context())
	if err != nil {
		return err
	}
	return s.writeAlerts(w, r, c)
}

// putAlerts: PUT /api/v1/system/alerts {"email","webhookUrl",
// "failedOperations","diskFreePercent","cpuPercent","memoryPercent","restarts",
// "discordUrl","telegram","serverOffline","certificates"}. What is left out
// keeps its value, and blank secrets keep the stored ones; "email": null and
// "telegram": null turn them off.
func (s *Server) putAlerts(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	c, bad, err := s.alerts.Update(r.Context(), body)
	if err != nil && bad {
		return errf(400, "invalid", "", "%s", err)
	} else if err != nil {
		return err
	}
	s.log.Info("notification settings saved", "by", actor(r), "email", c.Email != nil, "webhook", c.WebhookURL != "")
	return s.writeAlerts(w, r, c)
}

// testAlert sends a test notification with the saved settings:
// POST /api/v1/system/alerts/test {"channel"?: push|email|webhook|
// discord|telegram, "device"?: id}. Every destination's result comes back.
func (s *Server) testAlert(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	var only alert.Only
	if r.ContentLength != 0 {
		if err := readJSON(r, &only); err != nil {
			return err
		}
	}
	res, err := s.alerts.Test(r.Context(), only, actor(r))
	if res == nil {
		res = []alert.Result{}
	}
	if err != nil && len(res) == 0 {
		return errf(400, "nowhere", "turn on notifications on this device, or set up email, Discord, Telegram or a webhook", "%s", err)
	}
	ok := 0
	for _, x := range res {
		if x.OK {
			ok++
		}
	}
	writeJSON(w, 200, map[string]any{"results": res, "delivered": ok, "failed": len(res) - ok})
	return nil
}

// subscribePush adds this browser to the devices that get notifications:
// POST /api/v1/system/alerts/devices {"endpoint","keys":{"p256dh","auth"},"label"}
// (a PushSubscription's JSON plus a label).
func (s *Server) subscribePush(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	var req alert.Subscription
	if err := readJSON(r, &req); err != nil {
		return err
	}
	d, err := s.alerts.Subscribe(r.Context(), req.Device(r.UserAgent()))
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("device subscribed to notifications", "device", d.Label, "by", actor(r))
	writeJSON(w, 201, alert.DeviceView{ID: d.ID, Label: d.Label, CreatedAt: d.CreatedAt})
	return nil
}

// unsubscribePush: DELETE /api/v1/system/alerts/devices/{id}
func (s *Server) unsubscribePush(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	if err := s.alerts.Unsubscribe(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

// pruneImages removes old built images and stale build cache:
// POST /api/v1/system/prune
func (s *Server) pruneImages(w http.ResponseWriter, r *http.Request) error {
	rep, err := s.eng.PruneImages(r.Context(), KeepImages)
	if err != nil {
		return err
	}
	s.log.Info("image cleanup", "by", actor(r), "removed", len(rep.ImagesRemoved))
	writeJSON(w, 200, rep)
	return nil
}

// KeepImages is how many recent built images per service cleanup keeps
// besides the one running.
const KeepImages = 2
