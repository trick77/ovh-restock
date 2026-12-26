package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/ship/kit/httpx"
	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/ovh-restock/internal/ovh"
	"github.com/trick77/ovh-restock/internal/watch"
)

//go:embed page.html
var pageHTML string

// pageVersion tells an open tab that its style, script or header is of another build: it reloads then.
var pageVersion = func() string {
	h := sha256.Sum256([]byte(pageHTML))
	return hex.EncodeToString(h[:5])
}()

// iconSVG is the app icon (server rack on trakk's chip, user); iconVersion goes into its URL, it
// is cached for a year like the fonts.
//
//go:embed icon.svg
var iconSVG []byte

var iconVersion = func() string {
	h := sha256.Sum256(iconSVG)
	return hex.EncodeToString(h[:5])
}()

// fonts are the family's faces, as ../trakk ships them.
//
//go:embed fonts/*.woff2
var fonts embed.FS

// fontFiles are the fonts by file name; fontVersion goes into their URLs: they are cached for a year, a changed file
// needs a new URL.
var fontFiles, fontVersion = func() (map[string][]byte, string) {
	files := map[string][]byte{}
	h := sha256.New()
	ents, _ := fonts.ReadDir("fonts")
	for _, e := range ents {
		b, _ := fonts.ReadFile("fonts/" + e.Name())
		files[e.Name()] = b
		h.Write(b)
	}
	return files, hex.EncodeToString(h.Sum(nil))[:10]
}()

var page = template.Must(template.New("page").Funcs(template.FuncMap{
	"ago":    ago,
	"abs":    abs,
	"code":   code,
	"rowsOf": func(rs []row, p *pageData) rowsArg { return rowsArg{Rows: rs, Page: p} },
	"pos":    pos,
}).Parse(pageHTML))

// pos is x of width in percent, never in exponent form.
func pos(x, width int) string {
	return strconv.FormatFloat(float64(x)/float64(width)*100, 'f', 3, 64)
}

// rowsArg is what the "rows" template takes.
type rowsArg struct {
	Rows []row
	Page *pageData
}

const (
	maxPriceChanges = 20
)

// The page's views, one per menu entry.
const (
	viewOverview = "overview"
	viewHistory  = "history"
	viewWishes   = "wishes"
	viewCatalog  = "catalog"
)

type pageData struct {
	View        string // the rest of the data is filled for this view only, but for the header, alerts and footer
	Title       string
	PageVersion string
	FontVersion string
	IconVersion string
	PolledAt    time.Time
	PollErr     string
	CatalogAt   time.Time
	CatErr      string
	Ready       bool // a poll and a catalog are in: before that an empty view would be a guess
	Interval    string
	Datacenters []string
	DCLabels    []cell // the table headers: short name, full name as tooltip
	Channels    []string
	ChannelsOff []string // switched off with "!", by scheme
	Since       time.Time
	RefCPU      string
	Ref         *ovh.CPUInfo
	Headline    headline
	Wants       []wantRow
	InStockN    int   // wanted variants in stock: the menu's count and the title's
	InStock     []row // the wanted ones, then the just-above ones: muted, never counted (never pushed either)
	All         []row
	History     []histVariant
	HistW       int // the history's x axis, in minutes
	Days        int // 30 or 7 (?days=, remembered in a cookie)
	Quiet       []string
	Almost      []almostRow
	Ticks       []axisTick
	Activity    []activityRow
	Older       []activityRow // the rest of the log, folded: the overview fits a screen
	Prices      []priceRow
	MorePrices  bool
}

// cell is a table cell worked out in Go, so the template only prints: text, a CSS class, a tooltip.
type cell struct {
	Text, Class, Title string
}

// wantRow is one wish: how many watched variants it takes at all, and how many are in stock. Zero at all is the
// silent case a typo or a renamed spec makes, so the page flags it.
type wantRow struct {
	Label   string
	Rule    []cell // one pill per criterion
	All     int
	Near    int // just above it
	InStock int
	Last    cell
}

// row is a variant in a table.
type row struct {
	watch.Variant
	CPUName string
	Cores   string
	Multi   cell
	Single  cell
	Price   cell // the change against the previous price
	Setup   cell
	Last    cell
	DCs     []cell
	Offers  []cell // the DCs again by name, for a phone: the ones it is not sold out in
	SoldOut string // and the others: "rbx, gra"
	Out     bool
	Near    string // the rule it misses, when just above a wish
}

type histVariant struct {
	Name, Code, Desc string
	Near             string // the rule it misses, when just above a wish
	Was              cell
	Facts            []cell
	Rows             []histRow
}

// almostRow is a server new this week that is just above a wish.
type almostRow struct {
	row
	Why    string
	Listed time.Time
}

type histRow struct {
	DC    string
	Rects []rect
}

// rect is a segment of a history bar, in minutes from the window's start.
type rect struct {
	X, W  int
	Class string
	Title string
}

// axisTick is a midnight on the history's axis.
type axisTick struct {
	X    int
	Text string
	End  bool // too close to the right edge for a label after it
}

type priceRow struct {
	At                 time.Time
	Name, Code, Config string
	Rent, Setup        cell
	OldRent, OldSetup  string // set when that part changed
}

func (w *watcher) routes() http.Handler {
	mux := http.NewServeMux()
	// All at one depth: the page's relative URLs then hold under a proxy's sub-path too.
	mux.HandleFunc("GET /{$}", w.page(viewOverview))
	mux.HandleFunc("GET /history", w.page(viewHistory))
	mux.HandleFunc("GET /wishes", w.page(viewWishes))
	mux.HandleFunc("GET /catalog", w.page(viewCatalog))
	mux.HandleFunc("GET /fonts/{name}", serveFont)
	if w.hub != nil {
		mux.HandleFunc("GET /events", w.events)
	}
	mux.HandleFunc("GET /icon.svg", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "image/svg+xml")
		rw.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = rw.Write(iconSVG)
	})
	httpx.Health(mux, slog.Default())
	return mux
}

func serveFont(rw http.ResponseWriter, r *http.Request) {
	b, ok := fontFiles[r.PathValue("name")]
	if !ok {
		http.NotFound(rw, r)
		return
	}
	rw.Header().Set("Content-Type", "font/woff2")
	rw.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = rw.Write(b)
}

func (w *watcher) page(view string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) { w.servePage(rw, r, view) }
}

func (w *watcher) servePage(rw http.ResponseWriter, r *http.Request, view string) {
	w.mu.Lock()
	vs, state := w.variants, w.state
	d := pageData{
		View: view, PageVersion: pageVersion, FontVersion: fontVersion, IconVersion: iconVersion,
		PolledAt: w.polledAt, PollErr: w.pollErr, CatalogAt: w.catalogAt, CatErr: w.catErr,
		Interval:    short(time.Duration(w.cfg.Interval)),
		Datacenters: w.cfg.Datacenters, Channels: w.channels.Labels(), ChannelsOff: w.off,
	}
	w.mu.Unlock()
	d.Ready = !d.PolledAt.IsZero() && !d.CatalogAt.IsZero()
	for _, dc := range d.Datacenters {
		d.DCLabels = append(d.DCLabels, cell{Text: shortDC(dc), Title: dc})
	}
	now := time.Now()
	d.Since = state.Since
	if c, ok := ovh.CPU(w.cfg.ReferenceCPU); ok && c.Mark > 0 {
		d.Ref, d.RefCPU = &c, shortCPU(w.cfg.ReferenceCPU)
	}

	// scope: wanted or just above a wish; near: the rule each just-above one misses, by FQN.
	var wanted, scope []watch.Variant
	near := map[string]string{}
	for _, v := range vs {
		if w.cfg.Wanted(v) {
			wanted, scope = append(wanted, v), append(scope, v)
			if len(v.InStock()) > 0 {
				d.InStockN++
			}
		} else if why, ok := w.cfg.NearMiss(v); ok {
			scope, near[v.FQN] = append(scope, v), why
		}
	}
	d.Title = "OVH restock"
	if d.InStockN > 0 {
		d.Title += fmt.Sprintf("%s%d in stock", sep, d.InStockN)
	}

	if !d.Ready {
		d.Headline = newHeadline(nil, 0, false, state, now) // the other views say it is waiting in the same words
	}
	switch view {
	case viewOverview:
		d.InStock = d.inStock(scope, near, state, now)
		d.Activity = activity(scope, state.Changes(inScope(scope)), w.cfg, state, now)
		if len(d.Activity) > openActivity {
			d.Activity, d.Older = d.Activity[:openActivity], d.Activity[openActivity:]
		}
		d.Headline = newHeadline(wanted, d.InStockN, d.Ready, state, now)
	case viewHistory:
		d.Days = histDays(rw, r)
		window := time.Duration(d.Days) * 24 * time.Hour
		d.History, d.Quiet, d.Ticks, d.HistW = history(scope, near, state, now, window)
	case viewWishes:
		d.Wants = wantRows(w.cfg.Want, vs, !d.CatalogAt.IsZero(), state, now)
		d.Almost = d.almost(scope, near, state, now)
	case viewCatalog:
		d.Prices, d.MorePrices = priceChanges(vs, w.cfg, state, r.URL.Query().Get("all") == "1")
		for _, v := range vs {
			d.All = append(d.All, d.row(v, state, now))
		}
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(rw, &d); err != nil {
		slog.Warn("page not rendered", logging.Err(err))
	}
}

// inStock are scope's rows with stock: the wanted ones, then the just-above ones with the rule each misses.
func (d *pageData) inStock(scope []watch.Variant, near map[string]string, s watch.State, now time.Time) []row {
	var wanted, above []row
	for _, v := range scope {
		if len(v.InStock()) == 0 {
			continue
		}
		r := d.row(v, s, now)
		if why, ok := near[v.FQN]; ok {
			r.Near = why
			above = append(above, r)
			continue
		}
		wanted = append(wanted, r)
	}
	return append(wanted, above...)
}

// wantRows are the wishes with their counts among vs. named: the catalog is in, and with it the product names.
func wantRows(wants []watch.Want, vs []watch.Variant, named bool, s watch.State, now time.Time) []wantRow {
	var out []wantRow
	for i, want := range wants {
		var unknown []string
		if named {
			unknown = want.UnknownPlans(vs)
		}
		wr := wantRow{Label: want.Label(i), Rule: rule(want, unknown)}
		var matched []watch.Variant
		for _, v := range vs {
			if want.Matches(v) {
				matched = append(matched, v)
				wr.All++
				if len(v.InStock()) > 0 {
					wr.InStock++
				}
			} else if _, near := want.Near(v); near {
				wr.Near++
			}
		}
		wr.Last = lastCell(matched, s, now)
		out = append(out, wr)
	}
	return out
}

// histDays is the history's range, 30 or 7 days: ?days= picks it and a cookie keeps it for the next visit.
// No Path on the cookie: behind a proxy the page may sit under a sub-path, the browser defaults to the request's.
func histDays(rw http.ResponseWriter, r *http.Request) int {
	v := r.URL.Query().Get("days")
	if v == "7" || v == "30" {
		// Secure only over https (direct or via the proxy): a plain-http LAN visit would drop the cookie.
		secure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
		http.SetCookie(rw, &http.Cookie{Name: "days", Value: v, MaxAge: 365 * 24 * 3600, HttpOnly: true, //nolint:gosec // G124: Secure per request, set above
			Secure: secure, SameSite: http.SameSiteLaxMode})
	} else if c, err := r.Cookie("days"); err == nil {
		v = c.Value
	}
	if v == "7" {
		return 7
	}
	return 30
}

func (d *pageData) row(v watch.Variant, s watch.State, now time.Time) row {
	r := row{Variant: v, CPUName: shortCPU(v.CPU), Out: len(v.InStock()) == 0}
	if v.CPU != "" {
		c, ok := ovh.CPU(v.CPU)
		if ok && c.Cores > 0 {
			r.Cores = fmt.Sprintf("%dC/%dT", c.Cores, c.Threads)
		}
		switch {
		case d.Ref == nil:
		case !ok:
			r.Multi = cell{Text: "?", Class: "x eq", Title: "not in cpus.json: " + v.CPU}
		case c.Mark == 0:
			r.Multi = cell{Text: "?", Class: "x eq", Title: "no PassMark figure: " + c.Note}
		default:
			r.Multi = pct(c.Mark, d.Ref.Mark, "CPU Mark")
			r.Single = pct(c.Single, d.Ref.Single, "single thread")
		}
	}
	r.Price, r.Setup = priceCells(s.Prices[v.FQN])
	r.Last = lastCell([]watch.Variant{v}, s, now)
	var soldOut []string
	for _, dc := range d.Datacenters {
		c := dcCell(v.Stock[dc])
		r.DCs = append(r.DCs, c)
		switch {
		case v.Stock[dc] == "unavailable":
			soldOut = append(soldOut, dc)
		case c.Text != "":
			c.Text = shortDC(dc) + " " + c.Text
			r.Offers = append(r.Offers, c)
		}
	}
	r.SoldOut = shortDCs(soldOut)
	return r
}

// pct is a speed against the reference: "↑ 20 %", "↓ 40 %", "≈" within 5 %.
func pct(v, ref int, what string) cell {
	if v <= 0 || ref <= 0 {
		return cell{}
	}
	title := what + " " + thousands(v) + " vs " + thousands(ref)
	p := int(math.Round((float64(v)/float64(ref) - 1) * 100))
	switch {
	case p >= 5:
		return cell{Text: "↑ " + strconv.Itoa(p) + " %", Class: "x up", Title: title}
	case p <= -5:
		return cell{Text: "↓ " + strconv.Itoa(-p) + " %", Class: "x down", Title: title}
	}
	return cell{Text: "≈", Class: "x eq", Title: title}
}

// priceCells are the rent's and setup's change against the previous price point.
func priceCells(ps []watch.Price) (rent, setup cell) {
	n := len(ps)
	if n < 2 {
		return
	}
	cur, prev := ps[n-1], ps[n-2]
	if watch.RentChanged(cur.Rent, prev.Rent) {
		diff := cur.Rent - prev.Rent
		rent = cell{Text: "↓" + money(-diff), Class: "pd down",
			Title: "was " + money(prev.Rent) + " until " + cur.At.Local().Format("02.01.2006")}
		if diff > 0 {
			rent.Text, rent.Class = "↑"+money(diff), "pd up"
		}
	}
	// Setup: an arrow only, the old fee in the tooltip; the setup line sits under the rent and must stay narrow.
	if cur.Setup != prev.Setup {
		setup = cell{Text: "↓", Class: "pd down",
			Title: "setup was " + money(prev.Setup) + " until " + cur.At.Local().Format("02.01.2006")}
		if cur.Setup > prev.Setup {
			setup.Text, setup.Class = "↑", "pd up"
		}
	}
	return rent, setup
}

// lastCell is when any DC of vs was last in stock: "now, 2h" for the current streak, "3d" ago, or "–".
func lastCell(vs []watch.Variant, s watch.State, now time.Time) cell {
	var last, since time.Time
	in := false
	for _, v := range vs {
		e, ok := s.Seen[v.FQN]
		if !ok {
			continue
		}
		if e.Last.After(last) {
			last = e.Last
		}
		if e.In && len(v.InStock()) > 0 {
			in = true
			if since.IsZero() || e.Since.Before(since) {
				since = e.Since
			}
		}
	}
	switch {
	case in:
		return cell{Text: "now, " + compact(now.Sub(since)), Class: "last now", Title: "since " + abs(since)}
	case !last.IsZero():
		return cell{Text: ago(last), Title: abs(last)}
	case !s.Since.IsZero():
		return cell{Text: "–", Class: "sub", Title: "not seen since " + abs(s.Since)}
	}
	return cell{Text: "–", Class: "sub"}
}

func dcCell(a string) cell {
	switch {
	case a == "":
		return cell{}
	case a == "unavailable":
		return cell{Text: "✕", Class: "na", Title: a}
	case a == "unknown":
		return cell{Text: "?", Class: "na", Title: a}
	case a == "comingSoon":
		return cell{Text: "soon", Class: "pill soon", Title: a}
	case a == "72H":
		return cell{Text: a, Class: "pill slow", Title: "72H: orderable, delivery within 72 h"}
	case strings.HasPrefix(a, "1H"):
		// "1H-low"/"1H-high" is stock depth; the full value is in the tooltip, the column stays narrow.
		return cell{Text: "1H", Class: "pill on", Title: a + ": orderable"}
	case ovh.InStock(a):
		return cell{Text: a, Class: "pill on", Title: "orderable"}
	}
	return cell{Text: a, Class: "pill"}
}

// history is a block per in-scope variant (wanted or just above a wish) with stock in the window, a bar per DC it is
// listed in; the servers without go to quiet. near is the rule each just-above variant misses, by FQN.
func history(scope []watch.Variant, near map[string]string, s watch.State,
	now time.Time, window time.Duration) (hv []histVariant, quiet []string, ticks []axisTick, width int) {
	start := now.Add(-window)
	mins := func(t time.Time) int { return int(t.Sub(start) / time.Minute) }
	total := mins(now)
	clip := func(from, to time.Time, class, title string) (rect, bool) {
		if to.Before(start) || from.After(now) {
			return rect{}, false
		}
		// A minute at least, a single poll must show: the CSS draws stock no narrower than 3 px.
		x0 := min(max(mins(from), 0), total-1)
		return rect{X: x0, W: max(min(mins(to), total)-x0, 1), Class: class, Title: title}, true
	}
	var active []histVariant
	for _, v := range scope {
		h := histVariant{Name: v.Label(), Code: code(v.Name, v.PlanCode), Desc: desc(v), Near: near[v.FQN],
			Facts: stockFacts(v.FQN, s, len(v.InStock()) > 0, now, window)}
		if ps := s.Prices[v.FQN]; len(ps) >= 2 && watch.RentChanged(ps[len(ps)-1].Rent, ps[len(ps)-2].Rent) {
			h.Was = cell{Text: "was " + money(ps[len(ps)-2].Rent) + " until " + ps[len(ps)-1].At.Local().Format("02.01."),
				Class: "was"}
		}
		// Sold out is drawn from when the variant was tracked on: before, only in-scope pairs had history (until
		// 0.4). That is no data, not sold out.
		tracked := s.TrackedFrom(v.FQN)
		var base []rect
		for _, p := range s.Polled {
			if p.To.Before(tracked) {
				continue
			}
			if r, ok := clip(watch.Later(p.From, tracked), p.To, "h-out", ""); ok {
				base = append(base, r)
			}
		}
		stocked := false
		// The DCs it is listed in now, plus any it had stock in: OVH drops a DC from the list at times.
		dcs := slices.Collect(maps.Keys(v.Stock))
		for dc := range s.Spans[v.FQN] {
			if !slices.Contains(dcs, dc) {
				dcs = append(dcs, dc)
			}
		}
		slices.Sort(dcs)
		for _, dc := range dcs {
			hr := histRow{DC: shortDC(dc), Rects: base}
			for _, sp := range s.Spans[v.FQN][dc] {
				class, kind := "h-in", "1H"
				if sp.Slow {
					class, kind = "h-slow", "72H"
				}
				title := fmt.Sprintf("%s %s – %s (%s)", kind, abs(sp.From), abs(sp.To), compact(sp.To.Sub(sp.From)))
				if r, ok := clip(sp.From, sp.To, class, title); ok {
					hr.Rects = append(slices.Clip(hr.Rects), r)
					stocked = true
				}
			}
			h.Rows = append(h.Rows, hr)
		}
		if stocked {
			active = append(active, h)
		} else if !slices.Contains(quiet, h.Name) {
			quiet = append(quiet, h.Name)
		}
	}
	// A line per week in the 30 days, per day in the 7. Dates, not steps of 24 h: a day may have 23.
	step := 1
	if window > 7*24*time.Hour {
		step = 7
	}
	y, m, day := start.Local().Date()
	for i := 1; ; i += step {
		t := time.Date(y, m, day+i, 0, 0, 0, 0, time.Local)
		if !t.Before(now) {
			break
		}
		x := mins(t)
		ticks = append(ticks, axisTick{X: x, Text: t.Format("02.01."), End: x > total*9/10})
	}
	return active, quiet, ticks, total
}

// stockFacts is the line under a history block's name: how often it was in stock in the window, for how long, and
// when last. It counts what the bar shows, a restock that began before it included, with its full stay.
// in: in stock on the page now, the spans alone may still say so when it no longer is (see lastCell).
func stockFacts(fqn string, s watch.State, in bool, now time.Time, window time.Duration) []cell {
	ws := slices.DeleteFunc(s.Windows(fqn), func(w watch.StockWindow) bool { return !w.Touches(now.Add(-window), now) })
	if len(ws) == 0 {
		return nil
	}
	noun := "restocks"
	if len(ws) == 1 {
		noun = "restock"
	}
	facts := []cell{{Text: fmt.Sprintf("%d %s in %d days", len(ws), noun, int(window/(24*time.Hour)))}}
	var stays []time.Duration
	for _, w := range ws {
		if stay, ok := w.Stay(); ok {
			stays = append(stays, stay)
		}
	}
	slices.Sort(stays)
	switch n := len(stays); n {
	case 0:
	case 1:
		facts = append(facts, cell{Text: "stayed " + compact(stays[0])})
	default:
		facts = append(facts, cell{Text: "stays " + compact(median(stays)) + " (median)",
			Title: compact(stays[0]) + "–" + compact(stays[n-1])})
	}
	last := ws[len(ws)-1]
	if last.Open && in {
		return append(facts, cell{Text: "in stock now"})
	}
	return append(facts, cell{Text: "last " + compact(now.Sub(last.End)) + " ago", Title: abs(last.End)})
}

// median of ds, sorted and not empty.
func median(ds []time.Duration) time.Duration {
	n := len(ds)
	return (ds[(n-1)/2] + ds[n/2]) / 2 // odd n: the same one twice
}

func desc(v watch.Variant) string {
	parts := []string{}
	if v.CPU != "" {
		parts = append(parts, shortCPU(v.CPU))
	}
	parts = append(parts, fmt.Sprintf("%d GB", v.RAM))
	if d := v.DiskText(); d != "" {
		parts = append(parts, d)
	}
	if v.Priced {
		parts = append(parts, money(v.Rent)+" €")
	}
	return strings.Join(parts, ", ")
}

// sep is the middot in the page title, with an en space (U+2002) each side: plain spaces read cramped there.
const sep = " · "

// config is the short config line of the price table: "32 GB, 2×450GB NVME".
func config(v watch.Variant) string {
	parts := []string{fmt.Sprintf("%d GB", v.RAM)}
	for _, d := range v.Disks {
		parts = append(parts, d.String())
	}
	return strings.Join(parts, ", ")
}

// inScope is scope as a filter for watch.State.Changes: the state keeps every pair, the page shows these.
func inScope(scope []watch.Variant) func(string) bool {
	in := make(map[string]bool, len(scope))
	for _, v := range scope {
		in[v.FQN] = true
	}
	return func(fqn string) bool { return in[fqn] }
}

// priceChanges lists every price change, wanted variants first, newest first; all lists every variant's.
func priceChanges(vs []watch.Variant, c watch.Config, s watch.State, all bool) ([]priceRow, bool) {
	type item struct {
		r      priceRow
		wanted bool
	}
	var items []item
	for _, v := range vs {
		ps := s.Prices[v.FQN]
		for i := 1; i < len(ps); i++ {
			p, q := ps[i-1], ps[i]
			r := priceRow{At: q.At, Name: v.Label(), Code: code(v.Name, v.PlanCode), Config: config(v),
				Rent: cell{Text: money(q.Rent), Class: "sub"}, Setup: cell{Text: money(q.Setup), Class: "sub"}}
			if watch.RentChanged(q.Rent, p.Rent) {
				r.OldRent, r.Rent = money(p.Rent), moved(q.Rent, p.Rent)
			}
			if q.Setup != p.Setup {
				r.OldSetup, r.Setup = money(p.Setup), moved(q.Setup, p.Setup)
			}
			items = append(items, item{r, c.Wanted(v)})
		}
	}
	slices.SortStableFunc(items, func(a, b item) int {
		if a.wanted != b.wanted {
			if a.wanted {
				return -1
			}
			return 1
		}
		return b.r.At.Compare(a.r.At)
	})
	n := len(items)
	if !all {
		items = items[:min(n, maxPriceChanges)]
	}
	out := make([]priceRow, len(items))
	for i, it := range items {
		out[i] = it.r
	}
	return out, n > len(out)
}

func moved(cur, prev float64) cell {
	if cur < prev {
		return cell{Text: money(cur), Class: "x up"}
	}
	return cell{Text: money(cur), Class: "x down"}
}

// almost are the servers new in the last 7 days that are just above a wish: priced for the first time this week,
// after the first day of tracking (the first catalog prices everything).
// near is the rule each just-above variant misses, by FQN.
func (d *pageData) almost(scope []watch.Variant, near map[string]string, s watch.State, now time.Time) []almostRow {
	var out []almostRow
	for _, v := range scope {
		why, ok := near[v.FQN]
		ps := s.Prices[v.FQN]
		if !ok || !watch.JustListed(ps, s.Since, now) {
			continue
		}
		out = append(out, almostRow{row: d.row(v, s, now), Why: why, Listed: ps[0].At})
	}
	return out
}

// rule spells a wish out, a pill per criterion: "KS-LE-3", "RAM ≤ 64 GB", "NVME", "≤ 30 €/mo". A plan in unknown
// (no watched variant has it) is flagged: a typo would wait forever.
func rule(w watch.Want, unknown []string) []cell {
	var p []cell
	add := func(s string) { p = append(p, cell{Text: s, Class: "pill"}) }
	for _, pl := range w.Plans {
		if slices.Contains(unknown, pl) {
			p = append(p, cell{Text: pl, Class: "pill bad", Title: "no watched variant has this product"})
			continue
		}
		add(pl)
	}
	if w.RAMMin > 0 {
		add("RAM ≥ " + strconv.Itoa(w.RAMMin) + " GB")
	}
	if w.RAMMax > 0 {
		add("RAM ≤ " + strconv.Itoa(w.RAMMax) + " GB")
	}
	if w.Disk != "" {
		add(strings.ToUpper(w.Disk))
	}
	if w.DiskMin > 0 {
		add("disk ≥ " + ftoa(w.DiskMin) + " TB")
	}
	if w.CPU != "" {
		add("CPU “" + w.CPU + "”")
	}
	if w.CPUMinPct != nil {
		add(fmt.Sprintf("CPU ≥ %+d %%", *w.CPUMinPct))
	}
	if w.PriceMax > 0 {
		add("≤ " + ftoa(w.PriceMax) + " €/mo")
	}
	return p
}

// code is the product code shown beside a name, "" when the name already is the code (no catalog name).
func code(name, plan string) string {
	if name == "" || name == plan {
		return ""
	}
	return plan
}

// shortDC drops a 3-AZ region's prefix, so seven DC columns fit beside the table: "eu-west-par-a" → "par-a".
func shortDC(dc string) string {
	if p := strings.Split(dc, "-"); len(p) >= 4 {
		return strings.Join(p[len(p)-2:], "-")
	}
	return dc
}

func shortDCs(dcs []string) string {
	out := make([]string, len(dcs))
	for i, dc := range dcs {
		out[i] = shortDC(dc)
	}
	return strings.Join(out, ", ")
}

// shortCPU drops the vendor and spells a socket count one way: "Intel Xeon-D 1540" → "Xeon-D 1540",
// "2x AMD Epyc 9354" and "Dual AMD EPYC 9965" → "2× Epyc 9354", "2× EPYC 9965".
func shortCPU(s string) string {
	count := ""
	for _, p := range []string{"2x ", "Dual "} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			count, s = "2× ", rest
		}
	}
	for _, p := range []string{"Intel ", "AMD ", "INTEL "} {
		s = strings.TrimPrefix(s, p)
	}
	return count + s
}

// short drops a duration's zero tails: "2m0s" → "2m", "1h0m0s" → "1h", "10m0s" → "10m".
func short(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

// compact is a duration for people: "<1m", "42m", "5h", "1h 40m", "3d".
func compact(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 10*time.Hour:
		h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
		if m == 0 {
			return strconv.Itoa(h) + "h"
		}
		return fmt.Sprintf("%dh %dm", h, m)
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d"
}

// ago is "42m ago", or "never".
func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return compact(time.Since(t)) + " ago"
}

// abs is the time in TZ, for tooltips.
func abs(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}

func money(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

// thousands groups with ' as the family does: 15'234.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "'" + s[i:]
	}
	return s
}

func ftoa(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
