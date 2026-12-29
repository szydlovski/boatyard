package spec

import (
	"strings"
	"testing"
)

func onTailnet(sp *Service, hosts ...string) *Service {
	if sp.Tailscale == nil {
		sp.Tailscale = &Tailscale{}
	}
	for _, h := range hosts {
		sp.Tailscale.Domains = append(sp.Tailscale.Domains, PrivateDomain{Host: h, Port: 80})
	}
	return sp
}

func TestTailscaleDomains(t *testing.T) {
	sp := onTailnet(&Service{Kind: KindApp, Image: "nginx"}, " https://Wiki.Example.com/ ")
	sp.Normalize("wiki")
	if err := sp.Validate(); err != nil {
		t.Fatal(err)
	}
	if h := sp.Tailscale.Domains[0].Host; h != "wiki.example.com" {
		t.Error(h)
	}
	if rs := sp.Reached(); len(rs) != 1 || rs[0].Port != 80 || rs[0].Host != "" || len(sp.Served()) != 0 {
		t.Errorf("reached %+v, served %+v", rs, sp.Served())
	}
	for host, want := range map[string]string{"*.example.com": "wildcard", "wiki": "not a domain", "100.64.0.1": "not a domain", "a.tail1.ts.net": "ts.net", "a.localhost": "own computer", "a b.com": "not a domain"} {
		sp := onTailnet(&Service{Kind: KindApp, Image: "nginx"}, host)
		sp.Normalize("x")
		if err := sp.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", host, err)
		}
	}
	both := onTailnet(&Service{Kind: KindApp, Image: "nginx", Domains: []Domain{{Host: "wiki.example.com", Port: 80}}}, "wiki.example.com")
	both.Normalize("x")
	if err := both.Validate(); err == nil || !strings.Contains(err.Error(), "public domains too") {
		t.Errorf("public and private: %v", err)
	}
	db := onTailnet(&Service{Kind: KindDatabase, Database: &DB{Engine: EnginePostgres, Version: "17"}}, "db.example.com")
	db.Normalize("db")
	if err := db.Validate(); err == nil || !strings.Contains(err.Error(), "tailscale.private") {
		t.Errorf("database: %v", err)
	}
}

// Going back to a version from when the domain was public keeps it private.
func TestRollbackKeepsDomainsOnTailscale(t *testing.T) {
	old := &Service{Kind: KindApp, Domains: []Domain{{Host: "Wiki.example.com", Port: 80}, {Host: "www.example.com", Port: 80}}}
	old.KeepAccess(onTailnet(&Service{Kind: KindApp, Domains: []Domain{{Host: "www.example.com", Port: 80}}}, "wiki.example.com"))
	if len(old.Domains) != 1 || old.Domains[0].Host != "www.example.com" || len(old.TailscaleDomains()) != 1 {
		t.Errorf("%+v %+v", old.Domains, old.Tailscale)
	}
	old = &Service{Kind: KindApp, Domains: []Domain{{Host: "before.example.com", Port: 80}}}
	old.KeepAccess(onTailnet(&Service{Kind: KindApp}, "wiki.example.com"))
	if len(old.Domains) != 0 {
		t.Errorf("an earlier domain opened a service that is private now: %+v", old.Domains)
	}
}
