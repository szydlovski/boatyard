package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/mcp"
)

// plan and apply work with an apps file: several apps of one server, each a
// named group of services. The server works the plan out and gives it a
// number; an apply does what that plan showed, or nothing.

type appsRun struct {
	Number    int       `json:"number"`
	File      string    `json:"file"`
	State     string    `json:"state"`
	Actor     string    `json:"actor"`
	SHA       string    `json:"sha"`
	Dirty     bool      `json:"dirty"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"createdAt"`
	AppliedBy string    `json:"appliedBy"`
	AppliedAt string    `json:"appliedAt"`
	Result    []struct {
		App         string `json:"app"`
		Service     string `json:"service"`
		Action      string `json:"action"`
		State       string `json:"state"`
		Note        string `json:"note"`
		OperationID string `json:"operationId"`
	} `json:"result"`
}

type appsChange struct {
	App         string `json:"app"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	Action      string `json:"action"`
	From        string `json:"from"`
	Changes     []struct {
		Path string `json:"path"`
		From string `json:"from"`
		To   string `json:"to"`
		Op   string `json:"op"`
	} `json:"changes"`
	Backups  string   `json:"backups"`
	Deploy   string   `json:"deploy"`
	Waits    string   `json:"waits"`
	Note     string   `json:"note"`
	Warnings []string `json:"warnings"`
	Error    string   `json:"error"`
}

type appsPlan struct {
	Number   int          `json:"number"`
	File     string       `json:"file"`
	Panel    string       `json:"panel"`
	Nothing  bool         `json:"nothing"`
	Services []appsChange `json:"services"`
	Inputs   []struct {
		Project     string `json:"project"`
		Environment string `json:"environment"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Generate    bool   `json:"generate"`
		Set         bool   `json:"set"`
	} `json:"inputs"`
	Problems []string `json:"problems"`
	Warnings []string `json:"warnings"`
	Last     *appsRun `json:"lastApply"`
}

// appsFile is an apps file on this computer.
type appsFile struct {
	path  string
	text  string
	panel string
	// The checkout it is in: its commit, and whether the file differs.
	sha   string
	dirty bool
}

func readAppsFile(ctx context.Context, path string) (*appsFile, error) {
	if path == "" {
		return nil, errors.New("name the apps file, e.g. boatyard/main-server.json")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f := &appsFile{path: path, text: string(b)}
	var head struct {
		Panel string          `json:"panel"`
		Apps  json.RawMessage `json:"apps"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if head.Panel == "" || head.Apps == nil {
		return nil, fmt.Errorf(`%s isn't an apps file: it needs "id", "panel" and "apps" (boatyard apps export writes one). For a boatyard.json use boatyard stack plan`, path)
	}
	f.panel = head.Panel
	if sha, err := f.git(ctx, "rev-parse", "HEAD"); err == nil {
		f.sha = sha
		out, err := f.git(ctx, "status", "--porcelain", "--", filepath.Base(path))
		f.dirty = err != nil || out != ""
	}
	return f, nil
}

func (f *appsFile) git(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = filepath.Dir(f.path)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// appsClient signs in to the server the file is for.
func (a *app) appsClient(ctx context.Context, f *appsFile) (*mcp.Client, error) {
	if a.server == "" && a.env("BOATYARD_SERVER") == "" {
		a.server = "https://" + f.panel
		for base := range a.cfg.Servers {
			if u, err := url.Parse(base); err == nil && (strings.EqualFold(u.Host, f.panel) || strings.EqualFold(u.Hostname(), f.panel)) {
				a.server = base
			}
		}
	}
	return a.client(ctx)
}

// multi is a flag that may be given more than once, or with commas.
type multi []string

func (m *multi) String() string { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*m = append(*m, s)
		}
	}
	return nil
}

func (a *app) askPlan(ctx context.Context, c *mcp.Client, f *appsFile, adopt []string) (appsPlan, json.RawMessage, error) {
	body := map[string]any{"file": f.text}
	if len(adopt) > 0 {
		body["adopt"] = adopt
	}
	if f.sha != "" {
		body["sha"], body["dirty"] = f.sha, f.dirty
	}
	if s, r, id := a.env("GITHUB_SERVER_URL"), a.env("GITHUB_REPOSITORY"), a.env("GITHUB_RUN_ID"); s != "" && r != "" && id != "" {
		body["url"] = s + "/" + r + "/actions/runs/" + id
	}
	var raw json.RawMessage
	var p appsPlan
	err := c.JSON(ctx, "POST", "/apps/plan", nil, body, &raw)
	if err == nil {
		err = json.Unmarshal(raw, &p)
	}
	return p, raw, err
}

var errCantApply = errors.New("this file can't be applied until that is fixed")

func (a *app) cmdPlan(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	var adopt multi
	fs.Var(&adopt, "adopt", "")
	md := fs.Bool("markdown", false, "")
	js := fs.Bool("json", a.json, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: boatyard plan <apps file> [--adopt <app>] [--markdown]")
	}
	f, err := readAppsFile(ctx, pos[0])
	if err != nil {
		return err
	}
	c, err := a.appsClient(ctx, f)
	if err != nil {
		return err
	}
	p, raw, err := a.askPlan(ctx, c, f, adopt)
	if err != nil {
		return err
	}
	switch {
	case *js:
		if err := a.printJSON(raw); err != nil {
			return err
		}
	case *md:
		fmt.Fprint(a.out, p.markdown())
	default:
		p.print(a.out)
		a.gitNotes(ctx, f, p)
		if p.Number > 0 && !p.Nothing {
			fmt.Fprintf(a.out, "\nTo do this: boatyard apply %s --preview %d\n", pos[0], p.Number)
		}
	}
	if len(p.Problems) > 0 {
		return errCantApply
	}
	return nil
}

func (a *app) cmdApply(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	var adopt multi
	fs.Var(&adopt, "adopt", "")
	number := fs.Int("preview", 0, "")
	yes := fs.Bool("yes", false, "")
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: boatyard apply <apps file> [--preview <number>] [--adopt <app>] [--yes] [--no-wait]")
	}
	if *number != 0 && len(adopt) > 0 {
		return errors.New("--adopt belongs to the preview: make one with boatyard plan --adopt, then apply its number")
	}
	f, err := readAppsFile(ctx, pos[0])
	if err != nil {
		return err
	}
	c, err := a.appsClient(ctx, f)
	if err != nil {
		return err
	}
	// A preview named by its number was looked at already, and the server
	// refuses it when something else would happen now.
	seen := *number != 0
	if !seen {
		p, _, err := a.askPlan(ctx, c, f, adopt)
		if err != nil {
			return err
		}
		p.print(a.err)
		a.gitNotes(ctx, f, p)
		if len(p.Problems) > 0 {
			return errCantApply
		}
		if p.Nothing {
			return nil
		}
		*number = p.Number
	} else {
		var run appsRun
		if err := c.JSON(ctx, "GET", "/apps/runs/"+strconv.Itoa(*number), nil, nil, &run); err != nil {
			return err
		}
		from := ""
		if run.SHA != "" {
			from = " at commit " + trimSHA(run.SHA)
		}
		fmt.Fprintf(a.err, "Preview %d of %s, made by %s%s, %s.\n", run.Number, run.File, run.Actor, from, ago(run.CreatedAt.Format(time.RFC3339)))
	}
	if !*yes && !seen {
		fmt.Fprintf(a.err, "\nApply preview %d to %s? [y/N] ", *number, f.panel)
		line, err := bufio.NewReader(a.in).ReadString('\n')
		if err != nil && line == "" {
			return errors.New("nobody answered; say --yes to apply without asking")
		}
		if s := strings.ToLower(strings.TrimSpace(line)); s != "y" && s != "yes" {
			return errors.New("not applied")
		}
	}
	var run appsRun
	if err := c.JSON(ctx, "POST", "/apps/apply", nil, map[string]any{"file": f.text, "preview": *number}, &run); err != nil {
		return err
	}
	if *noWait {
		if a.json {
			return a.printJSON(run)
		}
		fmt.Fprintf(a.out, "Saved; the deploys run. Follow them: boatyard apps show %d\n", run.Number)
		return nil
	}
	return a.followApply(ctx, c, run)
}

// followApply prints what happens to each service until the apply is done.
func (a *app) followApply(ctx context.Context, c *mcp.Client, run appsRun) error {
	shown := map[string]string{}
	lost := time.Now()
	for {
		for _, r := range run.Result {
			if shown[r.Service] == r.State || r.State == "kept" && r.Action != "release" {
				continue
			}
			shown[r.Service] = r.State
			line := r.State
			if r.Action == "release" {
				line = "let go"
			}
			if r.Note != "" {
				line += ": " + r.Note
			}
			if !a.json {
				fmt.Fprintf(a.out, "  %-36s %s\n", r.Service, line)
			}
		}
		if run.State != "deploying" {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(a.poll):
		}
		var next appsRun
		if err := c.JSON(ctx, "GET", "/apps/runs/"+strconv.Itoa(run.Number), nil, nil, &next); err != nil {
			// The deploys go on without us: a request that got lost is no failure.
			if time.Since(lost) > quietWait {
				return fmt.Errorf("no answer from the server, where the apply goes on (boatyard apps show %d): %w", run.Number, err)
			}
			continue
		}
		run, lost = next, time.Now()
	}
	if a.json {
		if err := a.printJSON(run); err != nil {
			return err
		}
	}
	var failed, waiting []string
	for _, r := range run.Result {
		switch r.State {
		case "failed":
			failed = append(failed, r.Service)
		case "waiting":
			waiting = append(waiting, r.Service)
		}
	}
	if run.State == "failed" {
		if len(failed) == 0 {
			return errors.New("Boatyard was restarted while it deployed; apply the file again to finish")
		}
		return fmt.Errorf("saved, but not deployed: %s. Apply the file again to try once more", strings.Join(failed, ", "))
	}
	if !a.json {
		if len(waiting) > 0 {
			fmt.Fprintf(a.out, "Applied. Still waiting: %s\n", strings.Join(waiting, ", "))
		} else {
			fmt.Fprintln(a.out, "Applied.")
		}
	}
	return nil
}

func trimSHA(s string) string { return s[:min(len(s), 7)] }

// gitNotes warns when the file isn't what the repository has.
func (a *app) gitNotes(ctx context.Context, f *appsFile, p appsPlan) {
	if f.sha == "" {
		return
	}
	if f.dirty {
		fmt.Fprintf(a.err, "! %s has changes that aren't committed\n", f.path)
	}
	if p.Last == nil {
		return
	}
	if p.Last.Dirty {
		fmt.Fprintf(a.err, "! the last apply, by %s, had changes that weren't committed then\n", p.Last.AppliedBy)
	}
	if p.Last.SHA == "" || p.Last.SHA == f.sha {
		return
	}
	if s, _ := f.git(ctx, "rev-parse", "--is-shallow-repository"); s == "true" {
		return
	}
	if _, err := f.git(ctx, "merge-base", "--is-ancestor", p.Last.SHA, "HEAD"); err != nil {
		fmt.Fprintf(a.err, "! %s applied commit %s last, which your checkout doesn't have: pull first, or you may undo it\n", p.Last.AppliedBy, trimSHA(p.Last.SHA))
	}
}

// what says in a few words what happens to a service.
func (ch appsChange) what() string {
	var parts []string
	switch ch.Action {
	case "create":
		parts = append(parts, "new")
	case "adopt":
		parts = append(parts, "managed by the file from now on")
	case "rename":
		parts = append(parts, "renamed from "+ch.From)
	case "move":
		parts = append(parts, "moves here from the app "+ch.From)
	case "release":
		return "no longer in the file: keeps running, managed by hand"
	case "error":
		return "can't be applied: " + ch.Error
	case "unchanged":
		if ch.Deploy == "" && ch.Waits == "" {
			return "unchanged"
		}
		parts = append(parts, "unchanged, but not live yet")
	default:
		parts = append(parts, "changes")
	}
	switch ch.Deploy {
	case "deploy":
		parts = append(parts, "deploys")
	case "redeploy":
		parts = append(parts, "restarts")
	case "rebuild":
		parts = append(parts, "is rebuilt and restarts")
	case "routes":
		parts = append(parts, "nothing restarts")
	}
	if ch.Waits != "" {
		parts = append(parts, ch.Waits)
	}
	if ch.Note != "" {
		parts = append(parts, ch.Note)
	}
	return strings.Join(parts, ", ")
}

func (ch appsChange) mark() string {
	switch ch.Action {
	case "create":
		return "+"
	case "release":
		return "-"
	case "unchanged":
		return "="
	case "error":
		return "!"
	}
	return "~"
}

// lines are the changes of a service, one each.
func (ch appsChange) lines() []string {
	var out []string
	for _, c := range ch.Changes {
		switch c.Op {
		case "add":
			out = append(out, fmt.Sprintf("+ %s: %s", c.Path, c.To))
		case "remove":
			out = append(out, fmt.Sprintf("- %s: %s", c.Path, c.From))
		default:
			out = append(out, fmt.Sprintf("~ %s: %s → %s", c.Path, c.From, c.To))
		}
	}
	if ch.Backups != "" {
		out = append(out, "~ backups: "+ch.Backups)
	}
	return out
}

func (ch appsChange) quiet() bool {
	return ch.Action == "unchanged" && ch.Deploy == "" && ch.Waits == "" && len(ch.Warnings) == 0
}

// byApp groups the services: the app and where it is, then its services.
func (p appsPlan) byApp() (heads []string, groups [][]appsChange) {
	at := map[string]int{}
	list := slices.Clone(p.Services)
	slices.SortStableFunc(list, func(a, b appsChange) int { return strings.Compare(a.App, b.App) })
	for _, ch := range list {
		h := fmt.Sprintf("%s (%s.%s)", ch.App, ch.Project, ch.Environment)
		i, ok := at[h]
		if !ok {
			i = len(heads)
			at[h] = i
			heads, groups = append(heads, h), append(groups, nil)
		}
		groups[i] = append(groups[i], ch)
	}
	return heads, groups
}

func (p appsPlan) title() string {
	if p.Number > 0 {
		return fmt.Sprintf("Preview %d of %s for %s", p.Number, p.File, p.Panel)
	}
	return fmt.Sprintf("%s for %s", p.File, p.Panel)
}

// needed are the inputs a person still has to fill in.
func (p appsPlan) needed() []string {
	var out []string
	for _, in := range p.Inputs {
		if !in.Set && !in.Generate {
			out = append(out, fmt.Sprintf("%s in %s.%s needs a value (%s): boatyard vars set %s %s %s=…", in.Name, in.Project, in.Environment, firstOf(in.Description, "a shared variable"), in.Project, in.Environment, in.Name))
		}
	}
	return out
}

func (p appsPlan) print(w io.Writer) {
	fmt.Fprintln(w, p.title())
	heads, groups := p.byApp()
	for i, h := range heads {
		fmt.Fprintf(w, "\n%s\n", h)
		same := 0
		for _, ch := range groups[i] {
			if ch.quiet() {
				same++
				continue
			}
			fmt.Fprintf(w, "  %s %-20s %s\n", ch.mark(), ch.Service, ch.what())
			for _, l := range ch.lines() {
				fmt.Fprintf(w, "      %s\n", l)
			}
			for _, m := range ch.Warnings {
				fmt.Fprintf(w, "      ! %s\n", m)
			}
		}
		if same > 0 {
			fmt.Fprintf(w, "  = %d unchanged\n", same)
		}
	}
	fmt.Fprintln(w)
	for _, m := range append(slices.Clone(p.Warnings), p.needed()...) {
		fmt.Fprintln(w, "!", m)
	}
	for _, m := range p.Problems {
		fmt.Fprintln(w, "error:", m)
	}
	if p.Nothing && len(p.Problems) == 0 {
		fmt.Fprintln(w, "Nothing to change.")
	}
}

var mdSpecial = regexp.MustCompile("[\\\\`*_{}\\[\\]<>|#@]")

// mdText escapes what came from the server or the file: a pull request
// comment must not get links, mentions or markup from there.
func mdText(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")
	return mdSpecial.ReplaceAllStringFunc(s, func(m string) string { return fmt.Sprintf("&#%d;", m[0]) })
}

// markdown is the plan for a pull request.
func (p appsPlan) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "### Boatyard: %s\n\n", mdText(p.File+" for "+p.Panel))
	if len(p.Problems) > 0 {
		b.WriteString("**This can't be applied:**\n\n")
		for _, m := range p.Problems {
			fmt.Fprintf(&b, "- %s\n", mdText(m))
		}
		b.WriteString("\n")
	}
	if p.Nothing && len(p.Problems) == 0 {
		b.WriteString("Nothing to change.\n")
		return b.String()
	}
	count := map[string]int{}
	for _, ch := range p.Services {
		count[ch.mark()]++
	}
	fmt.Fprintf(&b, "%d new, %d changed, %d let go, %d unchanged.\n", count["+"], count["~"], count["-"], count["="])
	heads, groups := p.byApp()
	for i, h := range heads {
		rows, details := "", ""
		for _, ch := range groups[i] {
			if ch.quiet() {
				continue
			}
			rows += fmt.Sprintf("| %s | %s |\n", mdText(ch.Service), mdText(ch.what()))
			if l := ch.lines(); len(l) > 0 {
				details += ch.Service + "\n"
				for _, s := range l {
					details += "  " + strings.ReplaceAll(s, "```", "'''") + "\n"
				}
			}
		}
		if rows == "" {
			continue
		}
		fmt.Fprintf(&b, "\n**%s**\n\n| Service | What happens |\n|---|---|\n%s", mdText(h), rows)
		if details != "" {
			if len(details) > 12000 {
				details = details[:strings.LastIndex(details[:12000], "\n")] + "\n… and more: boatyard plan shows all of it\n"
			}
			fmt.Fprintf(&b, "\n<details><summary>Changes</summary>\n\n```\n%s```\n\n</details>\n", details)
		}
	}
	var notes []string
	for _, ch := range p.Services {
		for _, m := range ch.Warnings {
			notes = append(notes, ch.Service+": "+m)
		}
	}
	notes = append(append(notes, p.Warnings...), p.needed()...)
	if len(notes) > 0 {
		b.WriteString("\n**Worth a look**\n\n")
		for _, m := range notes {
			fmt.Fprintf(&b, "- %s\n", mdText(m))
		}
	}
	if p.Number > 0 {
		fmt.Fprintf(&b, "\nPreview %d. To apply it after the merge: `boatyard apply <file> --preview %d`\n", p.Number, p.Number)
	}
	return b.String()
}

func (a *app) cmdApps(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("apps", flag.ContinueOnError)
	out := fs.String("o", "", "")
	panel := fs.String("panel", "", "")
	values := fs.String("values", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	const use = "usage: boatyard apps | apps history [file id] | apps show <number> | apps export <file id> <app>=<service>,<service>… | <app>=<project>[.<environment>] [--values <NAME>,<service>.<NAME>…] [-o <file>]"
	switch {
	case len(pos) == 0:
		var v struct {
			Files []struct {
				File string `json:"file"`
				Apps []struct {
					App      string   `json:"app"`
					Services []string `json:"services"`
				} `json:"apps"`
				Last *appsRun `json:"lastApply"`
			} `json:"files"`
		}
		if err := c.JSON(ctx, "GET", "/apps", nil, nil, &v); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(v)
		}
		if len(v.Files) == 0 {
			fmt.Fprintln(a.out, "No apps file manages anything here. Start one from what runs: boatyard apps export <file id> <app>=<project>")
			return nil
		}
		for _, f := range v.Files {
			fmt.Fprint(a.out, f.File)
			if f.Last != nil {
				fmt.Fprintf(a.out, ", applied %s by %s", ago(f.Last.AppliedAt), f.Last.AppliedBy)
			}
			fmt.Fprintln(a.out)
			if len(f.Apps) == 0 {
				fmt.Fprintln(a.out, "  manages nothing now")
			}
			w := a.table()
			for _, ap := range f.Apps {
				fmt.Fprintf(w, "  %s\t%s\n", ap.App, strings.Join(ap.Services, ", "))
			}
			if err := w.Flush(); err != nil {
				return err
			}
		}
		return nil
	case pos[0] == "history" && len(pos) <= 2:
		q := url.Values{}
		if len(pos) == 2 {
			q.Set("file", pos[1])
		}
		var v struct {
			Runs []appsRun `json:"runs"`
		}
		if err := c.JSON(ctx, "GET", "/apps/runs", q, nil, &v); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(v)
		}
		w := a.table()
		fmt.Fprintln(w, "PREVIEW\tFILE\tAPPLIED\tBY\tCOMMIT\tSTATE")
		for _, r := range v.Runs {
			sha := trimSHA(r.SHA)
			if r.Dirty {
				sha += " + changes"
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", r.Number, r.File, ago(r.AppliedAt), r.AppliedBy, sha, r.State)
		}
		return w.Flush()
	case pos[0] == "show" && len(pos) == 2:
		n, err := strconv.Atoi(pos[1])
		if err != nil {
			return errors.New(use)
		}
		var run appsRun
		if err := c.JSON(ctx, "GET", "/apps/runs/"+strconv.Itoa(n), nil, nil, &run); err != nil {
			return err
		}
		if run.State == "preview" {
			fmt.Fprintf(a.out, "Preview %d of %s, by %s, wasn't applied.\n", run.Number, run.File, run.Actor)
			return nil
		}
		return a.followApply(ctx, c, run)
	case pos[0] == "export" && len(pos) >= 3:
		apps := map[string][]string{}
		for _, arg := range pos[2:] {
			name, list, ok := strings.Cut(arg, "=")
			if !ok || list == "" {
				return errors.New(use)
			}
			for _, ref := range strings.Split(list, ",") {
				refs, err := a.servicesOf(ctx, c, strings.TrimSpace(ref))
				if err != nil {
					return err
				}
				apps[name] = append(apps[name], refs...)
			}
		}
		body := map[string]any{"id": pos[1], "apps": apps}
		if *panel != "" {
			body["panel"] = *panel
		}
		if *values != "" {
			var names []string
			for _, n := range strings.Split(*values, ",") {
				if n = strings.TrimSpace(n); n != "" {
					names = append(names, n)
				}
			}
			body["values"] = names
		}
		var v struct {
			Text  string   `json:"text"`
			Notes []string `json:"notes"`
		}
		if err := c.JSON(ctx, "POST", "/apps/export", nil, body, &v); err != nil {
			return err
		}
		for _, n := range v.Notes {
			fmt.Fprintln(a.err, "!", n)
		}
		if *out == "" || *out == "-" {
			fmt.Fprint(a.out, v.Text)
			return nil
		}
		if _, err := os.Stat(*out); err == nil {
			return fmt.Errorf("%s is there already", *out)
		}
		if err := os.WriteFile(*out, []byte(v.Text), 0o644); err != nil {
			return err
		}
		var names []string
		for n := range apps {
			names = append(names, n)
		}
		slices.Sort(names)
		fmt.Fprintf(a.out, "Wrote %s. To hand these services over to it:\n  boatyard plan %s --adopt %s\n", *out, *out, strings.Join(names, ","))
		return nil
	}
	return errors.New(use)
}

// servicesOf turns project[.environment] into its services; a service stays
// as it is.
func (a *app) servicesOf(ctx context.Context, c *mcp.Client, ref string) ([]string, error) {
	parts := strings.Split(ref, ".")
	if len(parts) > 2 || strings.HasPrefix(ref, "svc_") {
		return []string{ref}, nil
	}
	env := "production"
	if len(parts) == 2 {
		env = parts[1]
	}
	var v struct {
		Services []serviceView `json:"services"`
	}
	if err := c.JSON(ctx, "GET", "/projects/"+url.PathEscape(parts[0]), nil, nil, &v); err != nil {
		return nil, fmt.Errorf("project %s: %w", parts[0], err)
	}
	var out []string
	for _, s := range v.Services {
		if s.Environment == env {
			out = append(out, s.ref())
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s.%s has no services", parts[0], env)
	}
	return out, nil
}
