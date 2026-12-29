package spec

import (
	"strings"
	"testing"
)

func TestTailscale(t *testing.T) {
	app := func(ts *Tailscale) *Service { return &Service{Kind: KindApp, Image: "nginx", Tailscale: ts} }
	s := app(&Tailscale{Private: &Private{Name: " Wiki ", Port: 80}, Reach: []string{"NAS:9000", "nas:9000", "box.tail1.ts.net:22"}})
	s.Normalize("x")
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Tailscale.Private.Name != "wiki" || strings.Join(s.Tailscale.Reach, " ") != "box.tail1.ts.net:22 nas:9000" {
		t.Errorf("%+v %+v", s.Tailscale, s.Tailscale.Private)
	}
	if got := s.Reached(); len(got) != 1 || got[0].Port != 80 {
		t.Errorf("reached %+v", got)
	}
	if s = app(&Tailscale{}); true {
		s.Normalize("x")
		if s.Tailscale != nil {
			t.Error("empty settings stay")
		}
	}
	for want, ts := range map[string]*Tailscale{
		"private.port":  {Private: &Private{}},
		"private.name":  {Private: &Private{Name: "a.b", Port: 80}},
		"compose stack": {Private: &Private{Port: 80, Target: "web"}},
		"a device and":  {Reach: []string{"nas"}},
		"1-65535":       {Reach: []string{"nas:0"}},
		"instead of":    {Reach: []string{"100.64.0.1:80"}},
		"not a device":  {Reach: []string{"localhost:80"}},
	} {
		s := app(ts)
		s.Normalize("x")
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	db := &Service{Kind: KindDatabase, Database: &DB{Engine: "redis", Version: "8"}, Tailscale: &Tailscale{Private: &Private{Port: 1}, Reach: []string{"nas:1"}}}
	db.Normalize("x")
	if err := db.Validate(); db.Tailscale.Private.Port != 6379 || err == nil || !strings.Contains(err.Error(), "only apps") {
		t.Errorf("database: %+v %v", db.Tailscale.Private, err)
	}
}
