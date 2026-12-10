// Command wattplane-query reads a SunSpec device over Modbus TCP and prints
// its decoded points. It only reads.
//
//	wattplane-query -addr localhost:5020
//	wattplane-query -model 124 -point ChaState,MinRsvPct,ChaSt
//	wattplane-query -model 160 -point DCW -json
//	wattplane-query -point W -watch 2s
//	wattplane-query -site -watch 2s
//
// TODO: Once more site drivers are added, replace the direct sunspec.Dial call
// with a shared driver.Open(...) factory in internal/driver/open.go (and a -driver flag).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/baazhq/wattplane/internal/driver/sunspec"
	"github.com/baazhq/wattplane/internal/site"
)

type row struct {
	Model       int    `json:"model"`
	Instance    int    `json:"instance,omitempty"`
	Point       string `json:"point"`
	Addr        uint16 `json:"addr"`
	Type        string `json:"type"`
	Units       string `json:"units,omitempty"`
	Raw         *int64 `json:"raw,omitempty"`
	Value       any    `json:"value"`
	Implemented bool   `json:"implemented"`
}

func main() {
	var (
		addr     = flag.String("addr", "localhost:5020", "comma-separated Modbus TCP address(es) of SunSpec device(s)")
		unit    = flag.Uint("unit", 1, "Modbus unit ID")
		timeout = flag.Duration("timeout", 3*time.Second, "request timeout")
		models  = flag.String("model", "", "comma-separated model IDs to show (default: all)")
		points  = flag.String("point", "", "comma-separated point names to show, case-insensitive (default: all)")
		all      = flag.Bool("all", false, "also show points that are not implemented")
		siteMode = flag.Bool("site", false, "show off-grid site summary instead of raw points")
		asJSON   = flag.Bool("json", false, "print JSON")
		watch    = flag.Duration("watch", 0, "read again at this interval until interrupted")
	)
	flag.Parse()

	if *unit > 247 {
		fail(fmt.Errorf("unit ID must be 0-247"))
	}
	modelSet, err := parseIDs(*models)
	if err != nil {
		fail(err)
	}
	pointSet := map[string]bool{}
	for _, p := range strings.Split(*points, ",") {
		if p = strings.TrimSpace(p); p != "" {
			pointSet[strings.ToLower(p)] = true
		}
	}

	var addrs []string
	for _, a := range strings.Split(*addr, ",") {
		if a = strings.TrimSpace(a); a != "" {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		fail(fmt.Errorf("at least one -addr is required"))
	}
	if len(addrs) > 1 && !*siteMode {
		fail(fmt.Errorf("multiple -addr values require -site mode"))
	}

	var readers []site.Reader
	var clients []*sunspec.Client
	for _, a := range addrs {
		c, err := sunspec.Dial(a, uint8(*unit), *timeout)
		if err != nil {
			fail(fmt.Errorf("connecting to %s: %w", a, err))
		}
		clients = append(clients, c)
		readers = append(readers, sunspec.NewSiteReader(c))
	}
	defer func() {
		for _, c := range clients {
			c.Close()
		}
	}()

	for {
		if *siteMode && len(readers) > 1 {
			mr, err := site.NewMultiReader(readers...)
			if err != nil {
				fail(err)
			}
			sup, err := mr.ReadAll(context.Background())
			if err != nil {
				fail(err)
			}
			if *asJSON {
				writeJSON(os.Stdout, *watch == 0, sup)
			} else {
				printSupplyTable(os.Stdout, sup)
			}
		} else if *siteMode {
			r, err := readers[0].Read(context.Background())
			if err != nil {
				fail(err)
			}
			if *asJSON {
				writeJSON(os.Stdout, *watch == 0, toSiteJSON(r))
			} else {
				printSiteTable(os.Stdout, r)
			}
		} else {
			dev, err := sunspec.ReadDevice(clients[0])
			if err != nil {
				fail(err)
			}
			rows := collect(dev, modelSet, pointSet, *all)
			if *asJSON {
				writeJSON(os.Stdout, *watch == 0, rows)
			} else {
				printTable(os.Stdout, dev, rows)
			}
		}
		if *watch == 0 {
			return
		}
		time.Sleep(*watch)
		if !*asJSON {
			fmt.Println()
		}
	}
}

func parseIDs(s string) (map[int]bool, error) {
	set := map[int]bool{}
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		id, err := strconv.Atoi(f)
		if err != nil {
			return nil, fmt.Errorf("bad model ID %q", f)
		}
		set[id] = true
	}
	return set, nil
}

func collect(dev *sunspec.Device, models map[int]bool, points map[string]bool, all bool) []row {
	var rows []row
	var walk func(m *sunspec.Model, g *sunspec.Group, inst int)
	walk = func(m *sunspec.Model, g *sunspec.Group, inst int) {
		for _, p := range g.Points {
			if g == m.Group && (p.Name == "ID" || p.Name == "L") {
				continue
			}
			if p.Type == "pad" || (!all && !p.Implemented) {
				continue
			}
			if len(points) > 0 && !points[strings.ToLower(p.Name)] {
				continue
			}
			rows = append(rows, toRow(m.ID, inst, p))
		}
		for _, sg := range g.Groups {
			walk(m, sg, sg.Index)
		}
	}
	for _, m := range dev.Models {
		if len(models) > 0 && !models[m.ID] {
			continue
		}
		walk(m, m.Group, 0)
	}
	return rows
}

func toRow(model, inst int, p *sunspec.Point) row {
	r := row{Model: model, Instance: inst, Point: p.Name, Addr: p.Addr, Type: p.Type, Units: strings.TrimSpace(p.Units), Implemented: p.Implemented}
	switch {
	case p.Type == "string" || p.Str != "":
		r.Value = p.Str
	default:
		raw := p.Raw
		r.Raw = &raw
		if p.Valid() {
			r.Value = p.Value
		}
	}
	return r
}

func printTable(w io.Writer, dev *sunspec.Device, rows []row) {
	var hdr []string
	for _, m := range dev.Models {
		name := m.Name
		if name == "" {
			name = "unknown"
		}
		hdr = append(hdr, fmt.Sprintf("%d %s @%d", m.ID, name, m.Addr))
	}
	fmt.Fprintf(w, "SunSpec base %d, models: %s\n\n", dev.Base, strings.Join(hdr, ", "))

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MODEL\tINST\tPOINT\tADDR\tTYPE\tRAW\tVALUE\tUNITS")
	for _, r := range rows {
		inst, raw, val := "", "", "-"
		if r.Instance > 0 {
			inst = strconv.Itoa(r.Instance)
		}
		if r.Raw != nil {
			raw = strconv.FormatInt(*r.Raw, 10)
		}
		switch v := r.Value.(type) {
		case string:
			val = strconv.Quote(v)
		case float64:
			if !math.IsNaN(v) {
				val = strconv.FormatFloat(v, 'f', -1, 64)
			}
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", r.Model, inst, r.Point, r.Addr, r.Type, raw, val, r.Units)
	}
	tw.Flush()
}

func writeJSON(w io.Writer, pretty bool, v any) {
	enc := json.NewEncoder(w)
	if pretty {
		enc.SetIndent("", "  ")
	}
	enc.Encode(v)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "wattplane-query:", err)
	os.Exit(1)
}

type siteSummary struct {
	site.Reading
	UsableWhAboveReserve float64  `json:"usable_wh_above_reserve"`
	AvailableNowW        float64  `json:"available_now_w"`
	HoursAtThisLoad      *float64 `json:"hours_at_this_load"`
}

func toSiteJSON(r site.Reading) siteSummary {
	s := siteSummary{
		Reading:              r,
		UsableWhAboveReserve: math.Round(r.UsableWhAboveReserve()),
		AvailableNowW:        r.AvailableNowW(),
	}
	if hrs, ok := r.HoursAtThisLoad(); ok {
		rounded := math.Round(hrs*100) / 100
		s.HoursAtThisLoad = &rounded
	}
	return s
}

func printSiteTable(w io.Writer, r site.Reading) {
	hrs := "-"
	if h, ok := r.HoursAtThisLoad(); ok {
		hrs = fmt.Sprintf("%.2f", h)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PV_W\tBATTERY_W\tLOAD_W\tSOC_PCT\tRESERVE_PCT\tUSABLE_WH\tAVAILABLE_W\tHOURS_AT_LOAD")
	fmt.Fprintf(tw, "%.0f\t%.0f\t%.0f\t%.1f\t%.1f\t%.0f\t%.0f\t%s\n",
		r.PVW, r.BatteryW, r.LoadW, r.SoCPct, r.ReservePct, r.UsableWhAboveReserve(), r.AvailableNowW(), hrs)
	tw.Flush()
}

func printSupplyTable(w io.Writer, s site.Supply) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "INVERTERS\tPV_W\tBATTERY_W\tLOAD_W\tMIN_SOC_PCT\tRESERVE_PCT\tAVAILABLE_W")
	fmt.Fprintf(tw, "%d\t%.0f\t%.0f\t%.0f\t%.1f\t%.1f\t%.0f\n",
		len(s.Inverters),
		float64(s.PVMW)/1000.0,
		float64(s.BatteryMW)/1000.0,
		float64(s.LoadMW)/1000.0,
		s.MinSoCPct,
		s.MaxReservePct,
		float64(s.AvailableNowMW)/1000.0,
	)
	tw.Flush()
}
