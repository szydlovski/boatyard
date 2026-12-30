package mesh

import (
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"boatyard/internal/tcpfwd"
)

// Ports of a service address that a container publishes on this whole
// server too (the proxy has 80 and 443). Docker's rules would send a call
// to such a port to that container, and its listener keeps the relay from
// taking the port. The relay then listens on another port, and a rule ahead
// of Docker's brings the calls there.

// RedirectChain is the nat chain with those rules.
const RedirectChain = "BOATYARD-RELAY"

// Redirects keeps such rules for the listeners of one forwarder in a chain of
// its own.
type Redirects struct {
	Chain   string
	mu      sync.Mutex
	applied string
	warned  time.Time
}

// RedirectRules is the chain's content in iptables-restore form, "" when
// there are no relays.
func RedirectRules(chain string, sts []tcpfwd.Status) string {
	var hosts []string
	var b strings.Builder
	fmt.Fprintf(&b, "*nat\n:%s - [0:0]\n", chain)
	for _, s := range sts {
		if !validV4(s.Host) || !s.Listening {
			continue
		}
		hosts = append(hosts, s.Host)
		if s.Actual != 0 {
			fmt.Fprintf(&b, "-A %s -d %s/32 -p tcp --dport %d -j DNAT --to-destination %s:%d\n", chain, s.Host, s.Port, s.Host, s.Actual)
		}
	}
	if len(hosts) == 0 {
		return ""
	}
	for _, h := range sortedUnique(hosts) {
		// Past Docker's rules for published ports.
		fmt.Fprintf(&b, "-A %s -d %s/32 -j ACCEPT\n", chain, h)
	}
	b.WriteString("COMMIT\n")
	return b.String()
}

// CanRedirect: this server has what the rules need.
func CanRedirect() bool {
	_, err := exec.LookPath("iptables-restore")
	return err == nil
}

// Sync makes the rules match the listeners.
func (r *Redirects) Sync(sts []tcpfwd.Status, log *slog.Logger) {
	r.mu.Lock()
	defer r.mu.Unlock()
	slices.SortFunc(sts, func(a, b tcpfwd.Status) int {
		return strings.Compare(fmt.Sprint(a.Host, " ", a.Port), fmt.Sprint(b.Host, " ", b.Port))
	})
	rules := RedirectRules(r.Chain, sts)
	if rules == "" && r.applied == "" {
		return
	}
	if rules == "" {
		rules = "*nat\n:" + r.Chain + " - [0:0]\nCOMMIT\n"
	}
	if _, err := exec.LookPath("iptables-restore"); err != nil {
		return // said once by the firewall
	}
	if rules == r.applied && natJump(r.Chain, "PREROUTING", "-C") == nil {
		return
	}
	err := restoreRules(rules)
	for _, chain := range []string{"PREROUTING", "OUTPUT"} {
		if err == nil && natJump(r.Chain, chain, "-C") != nil {
			err = natJump(r.Chain, chain, "-I")
		}
	}
	if err != nil {
		r.applied = ""
		if time.Since(r.warned) > 10*time.Minute {
			r.warned = time.Now()
			log.Warn("calls to ports this server publishes itself (80, 443) don't reach services here", "err", err)
		}
		return
	}
	r.applied = rules
}

func natJump(to, chain, op string) error {
	out, err := exec.Command("iptables", "-t", "nat", op, chain, "-j", to).CombinedOutput()
	if err != nil {
		return fmt.Errorf("jump to %s: %w: %s", to, err, strings.TrimSpace(string(out)))
	}
	return nil
}
