package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"boatyard/internal/mcp"
)

// diskUse is what GET /servers/{id}/disk answers, as far as it is shown.
type diskUse struct {
	Used   uint64 `json:"used"`
	Total  uint64 `json:"total"`
	Images struct {
		Bytes int64 `json:"bytes"`
		Items []struct {
			Names  []string `json:"names"`
			Bytes  int64    `json:"bytes"`
			State  string   `json:"state"`
			UsedBy []string `json:"usedBy"`
		} `json:"items"`
	} `json:"images"`
	BuildCache struct {
		Bytes int64 `json:"bytes"`
		Limit int64 `json:"limit"`
	} `json:"buildCache"`
	Volumes struct {
		Bytes int64 `json:"bytes"`
		Items []struct {
			Name   string   `json:"name"`
			Bytes  int64    `json:"bytes"`
			UsedBy []string `json:"usedBy"`
			Kept   string   `json:"kept"`
		} `json:"items"`
	} `json:"volumes"`
	Containers struct {
		Bytes int64 `json:"bytes"`
		Items []struct {
			Name    string `json:"name"`
			Service string `json:"service"`
			Bytes   int64  `json:"bytes"`
			Logs    int64  `json:"logs"`
		} `json:"items"`
	} `json:"containers"`
	Boatyard *struct {
		Bytes int64 `json:"bytes"`
		Items []struct {
			Name  string `json:"name"`
			Bytes int64  `json:"bytes"`
		} `json:"items"`
	} `json:"boatyard"`
	Other     int64 `json:"other"`
	Removable int64 `json:"removable"`
}

// diskSize writes bytes, "?" when nobody knows.
func diskSize(n int64) string {
	if n < 0 {
		return "?"
	}
	return size(n)
}

// diskTop is how many of the biggest things are listed.
const diskTop = 15

// cmdDisk shows what fills a server's disk, or cleans up.
func (a *app) cmdDisk(ctx context.Context, c *mcp.Client, args []string) error {
	if len(args) > 1 {
		return errors.New("usage: boatyard disk [server] | boatyard disk clean")
	}
	if len(args) == 1 && args[0] == "clean" {
		return a.diskClean(ctx, c)
	}
	id := "local"
	if len(args) == 1 && args[0] != "main" {
		var list []machine
		if err := c.JSON(ctx, "GET", "/servers", nil, nil, &list); err != nil {
			return err
		}
		id = ""
		for _, m := range list {
			if m.Name == args[0] || m.ID == args[0] {
				id = m.ID
			}
		}
		if id == "" {
			return fmt.Errorf("there is no server called %s: see boatyard machines", args[0])
		}
	}
	path := "/servers/" + url.PathEscape(id) + "/disk"
	if a.json {
		var raw any
		if err := c.JSON(ctx, "GET", path, nil, nil, &raw); err != nil {
			return err
		}
		return a.printJSON(raw)
	}
	var u diskUse
	if err := c.JSON(ctx, "GET", path, nil, nil, &u); err != nil {
		return err
	}
	if u.Total > 0 {
		fmt.Fprintf(a.out, "%s of %s used (%.0f%%)\n\n", size(int64(u.Used)), size(int64(u.Total)), float64(u.Used)*100/float64(u.Total))
	}
	w := a.table()
	fmt.Fprintf(w, "Volumes\t%s\n", diskSize(u.Volumes.Bytes))
	fmt.Fprintf(w, "Images\t%s\n", diskSize(u.Images.Bytes))
	fmt.Fprintf(w, "Build cache\t%s\tthe daily cleanup leaves at most %s\n", diskSize(u.BuildCache.Bytes), diskSize(u.BuildCache.Limit))
	fmt.Fprintf(w, "Containers and logs\t%s\n", diskSize(u.Containers.Bytes))
	if u.Boatyard != nil {
		fmt.Fprintf(w, "Boatyard's own files\t%s\n", diskSize(u.Boatyard.Bytes))
	}
	if u.Total > 0 {
		fmt.Fprintf(w, "Everything else\t%s\n", diskSize(u.Other))
	}
	if err := w.Flush(); err != nil {
		return err
	}

	type row struct {
		bytes            int64
		kind, name, what string
	}
	var rows []row
	for _, v := range u.Volumes.Items {
		what := strings.Join(v.UsedBy, ", ")
		if what == "" && v.Kept != "" {
			what = "old copy of " + v.Kept
		}
		rows = append(rows, row{v.Bytes, "volume", v.Name, cmp.Or(what, "no container has it")})
	}
	states := map[string]string{"kept": "needed by a service, a rollback or Boatyard", "removable": "goes with the next cleanup", "other": "unused, but it stays: not Boatyard's, or in no registry"}
	for _, im := range u.Images.Items {
		what := strings.Join(im.UsedBy, ", ")
		rows = append(rows, row{im.Bytes, "image", cmp.Or(strings.Join(im.Names, ", "), "(no name)"), cmp.Or(what, states[im.State], im.State)})
	}
	for _, x := range u.Containers.Items {
		rows = append(rows, row{x.Bytes, "container", x.Name, x.Service}, row{x.Logs, "logs", x.Name, x.Service})
	}
	if u.Boatyard != nil {
		for _, p := range u.Boatyard.Items {
			rows = append(rows, row{p.Bytes, "boatyard", p.Name, ""})
		}
	}
	slices.SortStableFunc(rows, func(x, y row) int { return cmp.Compare(y.bytes, x.bytes) })
	fmt.Fprintf(a.out, "\nThe biggest\n")
	w = a.table()
	for i, r := range rows {
		if i == diskTop || r.bytes < 1<<20 {
			break
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", diskSize(r.bytes), r.kind, r.name, r.what)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if u.Removable > 0 {
		fmt.Fprintf(a.out, "\nA cleanup would free about %s: boatyard disk clean\n", diskSize(u.Removable))
	}
	return nil
}

func (a *app) diskClean(ctx context.Context, c *mcp.Client) error {
	var r struct {
		ImagesRemoved     []string `json:"imagesRemoved"`
		SpaceReclaimed    uint64   `json:"spaceReclaimed"`
		RegistryReclaimed uint64   `json:"registryReclaimed"`
		Errors            []string `json:"errors"`
	}
	if err := c.JSON(ctx, "POST", "/system/prune", nil, nil, &r); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(r)
	}
	for _, i := range r.ImagesRemoved {
		fmt.Fprintln(a.out, "removed", i)
	}
	fmt.Fprintf(a.out, "freed %s\n", size(int64(r.SpaceReclaimed+r.RegistryReclaimed)))
	if len(r.Errors) > 0 {
		return errors.New(strings.Join(r.Errors, "\n"))
	}
	return nil
}
