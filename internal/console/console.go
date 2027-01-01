// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Package console is WattPlane's web console: pages made on the server
// from what the inventory manager, the simulator and the site controller
// answer. What it must keep, the replays it starts, it keeps in the
// inventory manager.
package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

//go:embed templates/*.html
var _templateFiles embed.FS

//go:embed static
var _staticFiles embed.FS

// DefaultSiteName is what the pages call the site. The site gets a name
// of its own with the "Create site" page.
const DefaultSiteName = "Site"

// NodeLister is the part of the inventory manager's QueryService the
// console reads the fleet from.
type NodeLister interface {
	ListNodes(ctx context.Context, in *inventoryv1.ListNodesRequest, opts ...grpc.CallOption) (*inventoryv1.ListNodesResponse, error)
}

// Config is what the console is started with.
type Config struct {
	// Email and PasswordHash are the one account: its sign-in email and
	// the bcrypt hash of its password.
	Email        string
	PasswordHash []byte
	// SessionKey signs the cookies. Sessions end when it changes.
	SessionKey []byte
	// SimulatorURL and ControllerURL are the HTTP addresses of the
	// simulator and the site controller, such as "http://host:8020".
	SimulatorURL  string
	ControllerURL string
	// DocsURL is the address the docs are under. The "Docs" links lead to
	// its README.md, and the links to one page to that page under it.
	DocsURL string
	// EvccURL is the evcc address New site offers for a real Solar +
	// battery site, as the site controller reaches it. Empty for none.
	EvccURL string
	// EvccLink is the address a person's browser opens for evcc's own
	// pages: where "Open evcc" leads for a site whose evcc address is
	// EvccURL. Another site's "Open evcc" opens its own address. Empty
	// for none.
	EvccLink string
	// SourceURL is where the "Source code" links lead: the source of the
	// program that is running, which its licence has it offer to everyone
	// who uses it over a network.
	SourceURL string
	// AgentChart is the address of the node agent's Helm chart, such as
	// "oci://registry.example/team/wattplane-node-agent", and AgentInventory
	// the inventory manager's host:port as the agents reach it. The
	// install command that "Add your GPU servers" and Settings show is
	// made of them and the site's token. AgentChart empty: the pages say
	// that none is set. AgentInventory empty: the console's own address
	// of the inventory manager.
	AgentChart, AgentInventory string
	// TokenKey makes the site's token, which the inventory manager keeps
	// only a hash of: with the same key the console shows the same token
	// after a restart. At least 32 bytes.
	TokenKey []byte
	// Budgets hands a replay's budget from outside to the inventory
	// manager's BudgetService, with the budget token. Nil: the console
	// has no token, and a replay cannot apply a budget.
	Budgets Budgets
	// Timeout bounds one call to another program. Zero means 3 seconds.
	Timeout time.Duration
	// HTTPClient makes the calls to the simulator and the controller. Nil
	// means http.DefaultClient.
	HTTPClient *http.Client
	// SeedDemoSites makes the local demo's two sites, "Apartment garage"
	// and "Rooftop", when the inventory manager keeps no site.
	SeedDemoSites bool
	// DemoGarageLimitW and DemoGaragePeakW are the grid connection and the
	// charger peak of the demo's "Apartment garage", in watts. Zero means
	// 5,000 and 3,500 W, the garage of the smaller simulated fleet.
	DemoGarageLimitW, DemoGaragePeakW float64
	// WatchEvery is how often the console looks at a run that is going.
	// Zero means 2 seconds.
	WatchEvery time.Duration
	// SimulatorGrace is how long the simulator may fail to answer before
	// a run that is going is ended as failed. Zero means 30 seconds.
	SimulatorGrace time.Duration
	// SettleFor is the longest a replay on a grid connection waits,
	// before it starts, for the GPUs to come down under the connection
	// limit. Zero means 15 seconds; below zero it does not wait.
	SettleFor time.Duration
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Logger receives one line per failed call. Nil means log.Default().
	Logger *log.Logger
}

// Server serves the console's pages.
type Server struct {
	cfg   Config
	nodes NodeLister
	inv   Inventory
	sim   sim
	// opMu is held by whatever starts, follows or ends a run, one at a
	// time. resumed says that a run left going by an earlier console has
	// been looked for.
	opMu    sync.Mutex
	resumed bool
	// restoring says that the console waits for the GPUs to come back to
	// their default limits, to leave the agents in recommend mode then.
	restoring restoreWatch
	// mu guards current, the run that is going, rows, the traces' days
	// read so far, saved, the saved days read so far, and uploads, the
	// files that passed their checks and wait to be saved.
	mu      sync.Mutex
	current *liveRun
	rows    map[string][]float64
	saved   map[int64]savedTrace
	uploads map[string]pendingUpload
	// tokens is the token of each site once read, by the id of the real
	// site, zero for the install's own; mu guards it too.
	tokens map[int64]string
	// capTokens is the cap token of each real site once read, by its id,
	// and answered the real sites whose loop has answered the console;
	// mu guards both.
	capTokens map[int64]string
	answered  map[int64]bool
	// real is the real sites as the side menu last read them.
	real realSitesCache
	// resultMu guards result, the last finished run as the Overview shows
	// it, and comparedAt, when the simulator was last asked for the fixed
	// limits of a run that has none.
	resultMu   sync.Mutex
	result     *result
	comparedAt time.Time
	// keptMu guards kept, the last few finished runs with their rows by
	// run id, and keptIDs, their ids from the one kept longest.
	keptMu  sync.Mutex
	kept    map[int64]*result
	keptIDs []int64
	// dayMu guards liveDays, what the Live page keeps of each real site's
	// day so far, and zones, the clock the site controller last named
	// for each, both by the site's id.
	dayMu    sync.Mutex
	liveDays map[int64]*realDay
	zones    map[int64]*time.Location
	auth     *auth
	pages    map[string]*template.Template
	// signIn is the page without the shell.
	signIn *template.Template
	static http.Handler
}

// New returns a console on the inventory manager inv.
func New(inv Inventory, cfg Config) (*Server, error) {
	switch {
	case inv == nil:
		return nil, errors.New("console: no inventory manager")
	case cfg.Email == "":
		return nil, errors.New("console: no sign-in email")
	case len(cfg.SessionKey) < 32:
		return nil, errors.New("console: the session key must be at least 32 bytes")
	case len(cfg.TokenKey) < sitetoken.MinKeyLen:
		return nil, fmt.Errorf("console: the token key must be at least %d bytes", sitetoken.MinKeyLen)
	}
	if _, err := bcrypt.Cost(cfg.PasswordHash); err != nil {
		return nil, fmt.Errorf("console: the password hash is not a bcrypt hash: %w", err)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 3 * time.Second
	}
	if cfg.WatchEvery <= 0 {
		cfg.WatchEvery = 2 * time.Second
	}
	if cfg.SimulatorGrace <= 0 {
		cfg.SimulatorGrace = 30 * time.Second
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	cfg.SimulatorURL = strings.TrimRight(cfg.SimulatorURL, "/")
	cfg.ControllerURL = strings.TrimRight(cfg.ControllerURL, "/")

	one := &bySite{Inventory: inv}
	s := &Server{
		cfg:      cfg,
		nodes:    one,
		inv:      one,
		liveDays: map[int64]*realDay{}, zones: map[int64]*time.Location{},
		tokens: map[int64]string{}, capTokens: map[int64]string{}, answered: map[int64]bool{},
		sim:  sim{base: cfg.SimulatorURL, client: cfg.HTTPClient, timeout: cfg.Timeout},
		rows: map[string][]float64{}, saved: map[int64]savedTrace{}, uploads: map[string]pendingUpload{},
		auth:  newAuth(cfg.Email, cfg.PasswordHash, cfg.SessionKey, cfg.Now),
		pages: map[string]*template.Template{},
	}
	for _, page := range []string{"overview", "compare", "gpus", "replay", "running", "add-servers", "settings", "upload", "delete-site", "sites", "new-site", "site", "set-limits", "stop-limits", "live"} {
		t, err := template.ParseFS(_templateFiles, "templates/layout.html", "templates/logo.html", "templates/fields.html", "templates/install.html", "templates/sunchart.html", "templates/plot.html", "templates/"+page+".html")
		if err != nil {
			return nil, fmt.Errorf("console: %w", err)
		}
		s.pages[page] = t
	}
	var err error
	if s.signIn, err = template.ParseFS(_templateFiles, "templates/sign-in.html", "templates/logo.html"); err != nil {
		return nil, fmt.Errorf("console: %w", err)
	}
	static, err := fs.Sub(_staticFiles, "static")
	if err != nil {
		return nil, fmt.Errorf("console: %w", err)
	}
	s.static = http.StripPrefix("/static/", http.FileServerFS(static))
	return s, nil
}

// Handler returns the console's HTTP handler:
//
//	GET  /healthz    "ok"
//	GET  /static/    the stylesheet, the scripts and the fonts
//	GET  /sign-in    the sign-in page
//	POST /sign-in    signs in
//
// and, for a browser that has signed in:
//
//	POST /sign-out   ends the session
//	GET  /           leads to Sites
//	GET  /sites      Sites: every site, and "New site"
//	POST /sites/open opens a site
//	GET  /sites/new  New site
//	POST /sites/new  stores a new site and opens it
//	GET  /sites/new/evcc  the box "Inverter and battery" alone, which reloads
//	GET  /live       Live: the real site's power as it is now
//	GET  /live/live  the part of it that reloads
//	GET  /results    Results: the open site's last replay
//	GET  /site       Site: the open site's name and numbers
//	POST /site       stores them
//	GET  /site/delete   Delete site: what goes and what stays
//	POST /site/delete   deletes the open site
//	GET  /gpus       GPUs
//	GET  /gpus/live  the part of GPUs that reloads
//	GET  /replay            Replay: choose a day, or the run that is going
//	POST /replay/start      starts a replay
//	GET  /replay/run        the replay that is running
//	GET  /replay/run/live   the part of it that reloads
//	POST /replay/stop       stops the replay
//	GET  /replay/upload       Bring your own data
//	POST /replay/upload       checks a file of readings
//	POST /replay/upload/save  saves a file that passed and chooses its day
//	GET  /gpus/add          Add your GPU servers
//	GET  /gpus/add/live     the part of it that reloads
//	GET  /settings          Settings: every setting, read-only
//
// A real site has no replays: on one, Replay, Results and the pages under
// them lead to Live, and on a simulated site Live leads to Replay.
//
// Anything else from a browser without a session goes to sign-in.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.Handle("GET /static/", s.static)
	mux.HandleFunc("GET /sign-in", s.handleSignInPage)
	mux.HandleFunc("POST /sign-in", s.handleSignIn)

	mux.Handle("POST /sign-out", s.signedIn(s.handleSignOut))
	mux.Handle("GET /{$}", s.signedIn(s.handleRoot))
	mux.Handle("GET /sites", s.signedIn(s.handleSites))
	mux.Handle("POST /sites/open", s.signedIn(s.handleSiteOpen))
	mux.Handle("GET /sites/new", s.signedIn(s.handleNewSite))
	mux.Handle("POST /sites/new", s.signedIn(s.handleNewSitePost))
	mux.Handle("GET /sites/new/evcc", s.signedIn(s.handleEvccBox))
	mux.Handle("GET /results", s.onSimulated(s.handleOverview))
	mux.Handle("GET /results/compare", s.onSimulated(s.handleCompare))
	mux.Handle("GET /live", s.inSite(s.handleLive))
	mux.Handle("GET /live/live", s.signedIn(s.handleLiveLive))
	mux.Handle("GET /site/evcc", s.signedIn(s.handleEvccBox))
	mux.Handle("GET /site", s.inSite(s.handleSitePage))
	mux.Handle("POST /site", s.inSite(s.handleSitePagePost))
	mux.Handle("GET /site/delete", s.inSite(s.handleDeleteSite))
	mux.Handle("POST /site/delete", s.inSite(s.handleDeleteSitePost))
	mux.Handle("GET /gpus", s.inSite(s.handleGPUs))
	mux.Handle("GET /gpus/live", s.signedIn(s.handleGPUsLive))
	mux.Handle("GET /replay", s.onSimulated(s.handleReplay))
	mux.Handle("POST /replay/start", s.signedIn(s.handleReplayStart))
	mux.Handle("GET /replay/run", s.onSimulated(s.handleRunning))
	mux.Handle("GET /replay/run/live", s.signedIn(s.handleRunningLive))
	mux.Handle("POST /replay/stop", s.signedIn(s.handleReplayStop))
	mux.Handle("GET /replay/upload", s.onSimulated(s.handleUpload))
	mux.HandleFunc("POST /replay/upload", s.handleUploadPost)
	mux.Handle("POST /replay/upload/save", s.signedIn(s.handleUploadSave))
	// Add your GPU servers opens with no site too: a new installation
	// adds its servers first.
	mux.Handle("GET /gpus/set-limits", s.inSite(s.handleSetLimits))
	mux.Handle("POST /gpus/set-limits", s.inSite(s.handleSetLimitsPost))
	mux.Handle("GET /gpus/stop-limits", s.inSite(s.handleStopLimits))
	mux.Handle("POST /gpus/stop-limits", s.inSite(s.handleStopLimitsPost))
	mux.Handle("GET /gpus/add", s.signedIn(s.handleAddServers))
	mux.Handle("GET /gpus/add/live", s.signedIn(s.handleAddServersLive))
	mux.Handle("GET /settings", s.signedIn(s.handleSettings))
	// Where the site's form and "Delete site" were before the Site page.
	mux.Handle("GET /create-site", s.signedIn(moved("/sites/new")))
	mux.Handle("GET /settings/delete", s.signedIn(moved("/site/delete")))
	// Every other path needs a session too, before it is not found.
	mux.Handle("/", s.signedIn(func(w http.ResponseWriter, r *http.Request, _ session) {
		http.NotFound(w, r)
	}))
	return headers(s.forSiteInUse(mux))
}

// moved answers a page's old address with its new one.
func moved(to string) func(http.ResponseWriter, *http.Request, session) {
	return func(w http.ResponseWriter, r *http.Request, _ session) {
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
}

// headers sets what every answer carries: nothing is loaded from another
// origin, and no other site can frame the console.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// The pages carry their styles inline, as the design does.
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// signedIn wraps a handler that needs a session. A browser without one is
// sent to sign-in. A form must carry the session's token.
func (s *Server) signedIn(next func(http.ResponseWriter, *http.Request, session)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.auth.session(r)
		if !ok {
			http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !s.auth.goodToken(r, sess) {
			http.Error(w, "This form is out of date. Go back, reload the page and try again.", http.StatusForbidden)
			return
		}
		if s.gone(r) {
			// The real site in the address is not there any more. The
			// part of Live that reloads leaves on a 204, and the other
			// parts reload their page on anything that is not theirs.
			switch {
			case r.URL.Path == "/live/live":
				w.WriteHeader(http.StatusNoContent)
				return
			case isFragment(r.URL.Path):
				http.NotFound(w, r)
				return
			}
			http.Redirect(w, r, "/sites", http.StatusSeeOther)
			return
		}
		next(w, r, sess)
	})
}

// signInPage is what the sign-in template shows.
type signInPage struct {
	DocsURL string
	// SourceURL is where "Source code" leads.
	SourceURL string
	Token     string
	Email     string
	// Error is the line under the password field. Empty with none.
	Error string
}

func (s *Server) handleSignInPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth.session(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.renderSignIn(w, r, http.StatusOK, "", "")
}

func (s *Server) renderSignIn(w http.ResponseWriter, r *http.Request, status int, email, problem string) {
	page := signInPage{DocsURL: docsIndexURL(s.cfg.DocsURL), SourceURL: s.cfg.SourceURL, Token: s.auth.visitorToken(w, r), Email: email, Error: problem}
	s.render(w, r, status, s.signIn, "sign-in.html", page)
}

func (s *Server) handleSignIn(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	email := r.PostFormValue("email")
	if !s.auth.goodVisitorToken(r) {
		// The form is older than its cookie, or was not ours. A fresh one
		// works.
		s.renderSignIn(w, r, http.StatusForbidden, email, "This page was open too long. Enter the password again.")
		return
	}
	addr := clientAddr(r)
	if s.auth.blocked(addr) {
		w.Header().Set("Retry-After", "60")
		s.renderSignIn(w, r, http.StatusTooManyRequests, email, "Too many tries. Wait a minute, then try again.")
		return
	}
	if !s.auth.check(email, r.PostFormValue("password")) {
		s.auth.failedSignIn(addr)
		s.renderSignIn(w, r, http.StatusUnauthorized, email, "The email or the password is not right. Check both and try again.")
		return
	}
	s.auth.start(w, r)
	http.Redirect(w, r, "/sites", http.StatusSeeOther)
}

func (s *Server) handleSignOut(w http.ResponseWriter, r *http.Request, sess session) {
	s.auth.end(w, r, sess)
	http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
}

// shell is what the sidebar and the top bar show on every page.
type shell struct {
	// Site is the open site's name and Type its type, such as "EV
	// charging site". InSite is false on the pages that belong to no
	// site, Sites and New site, and while no site is open: the side menu
	// then holds "Sites" only.
	Site, Type string
	InSite     bool
	// SourceURL is where "Source code" at the foot of the side menu leads.
	SourceURL string
	// Mode is the tag under the site type, which follows the open site:
	// "Simulation", "Simulated site, real GPUs", "Live" or "Live site,
	// simulated GPUs". Empty with no server, and with servers of both
	// kinds. ModeLive draws it in the good colours with a dot: "Live".
	Mode     string
	ModeLive bool
	// Live is true while the open site is a real site: the side menu
	// then holds Live, GPUs and Site, and the box lists no other site.
	Live bool
	// Fleet is the line under the site's name, such as "8 GPUs on 2
	// servers".
	Fleet        string
	ControllerUp bool
	DocsURL      string
	// Token is the session's token, for the forms.
	Token string
	// Others are the simulated sites that are not the site in use, and
	// Reals the real ones, for the list the site box at the top of the
	// side menu opens: real sites first. Grouped is true with a real
	// site: the list then names its two groups.
	Others  []siteTile
	Reals   []realSite
	Grouped bool
	// ControllerDown is what the foot of the side menu says while the
	// site controller does not answer for the site in use, and Starting
	// is true while that is a new site whose loop has not answered yet.
	ControllerDown string
	Starting       bool
}

// page is what a page's template gets.
type page struct {
	// Page names the page in the sidebar: overview, replay, gpus or
	// settings.
	Page  string
	Title string
	Shell shell
	// DocsURL is where the page's own links to the docs lead.
	DocsURL string
	// NumbersURL is the docs page that shows how the numbers of the
	// sample charging site are worked out.
	NumbersURL string
	// Fleet is set on the GPUs page.
	Fleet gpusView
	// Parent, if set, is the page this one belongs under in the top bar,
	// and ParentURL its address.
	Parent, ParentURL string
	// Choose is set on the Replay page and Run on the page of a running
	// replay.
	Choose *choosePage
	Run    *runningPage
	// Live is set on the Live page of a real site.
	Live *livePage
	// Result is set on the Overview once a replay has finished, and
	// Problem when the result could not be read. CanCompare is true when
	// the open site has at least two finished replays. Compare is set on
	// the Compare replays page.
	Result     *resultPage
	CanCompare bool
	Compare    *comparePage
	Problem    string
	// BudgetNow is the Overview's line about a budget from outside that
	// is in force while no replay runs. Empty with none.
	BudgetNow string
	// AddServers puts "Add servers" in the top bar, on GPUs.
	AddServers bool
	// Servers is set on "Add your GPU servers", Site on New site and on
	// the Site page, and Sites on the Sites page. CancelURL is where
	// "Cancel" on New site leads; empty leaves the button out.
	// SetLimits and StopLimits are set on the two pages that change what
	// the agents do with limits.
	SetLimits  *setLimitsPage
	StopLimits *stopLimitsPage
	Servers    *serversView
	Site       *siteForm
	Sites      *sitesPage
	CancelURL  string
	// All is the read-only list under the site form on Settings; nil
	// when the settings could not be read.
	All *allSettings
	// Delete is set on "Delete this site".
	Delete *deleteSitePage
	// Upload is set on "Bring your own data".
	Upload *uploadPage
	// Install is the command that adds GPU servers, set on "Add your GPU
	// servers" and Settings; InstallProblem says why it is not there.
	// Connected is the servers that report, such as "8 GPUs on 2
	// servers".
	Install, InstallProblem, Connected, ConnectedVerb string

	// settings is every setting as newPage read them; nil if it could
	// not.
	settings map[string]*inventoryv1.Setting
}

// gpusView is the part of the GPUs page that reloads.
type gpusView struct {
	fleet
	// AtRest is true when no replay is running and every GPU is at full
	// power.
	AtRest bool
	// Error says that the inventory manager did not answer. Empty when it
	// did.
	Error string
	// Limits is the bar under the four figures on real GPUs, nil in
	// Simulation. Wants is true in Recommend only: the last column is
	// then what WattPlane wants, and WantsText the line above the table.
	Limits    *limitsBar
	Wants     bool
	WantsText string
}

// newPage reads what the shell shows and returns the page's data with it.
// f is the fleet if the caller has read it already.
func (s *Server) newPage(r *http.Request, sess session, name, title string, f *fleet) page {
	if f == nil {
		read, err := s.fleet(r.Context())
		if err != nil {
			s.cfg.Logger.Printf("console: list nodes: %v", err)
		}
		f = &read
	}
	site, kind := DefaultSiteName, ""
	settings, err := s.settings(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list settings: %v", err)
	} else {
		site, kind = siteName(settings), siteOf(settings).Place.Name
	}
	all, open, err := s.sites(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
	}
	live := settings != nil && isLive(settings)
	tag, tagLive := siteTag(*f, live)
	// The list under the site box: every site but the one in use, the
	// real sites first.
	var others []siteTile
	var reals []realSite
	for _, st := range s.realSites(r.Context(), all, false) {
		if st.ID != open.GetId() {
			st.URL = pageOf(st.ID, "/live")
			reals = append(reals, st)
		}
	}
	grouped := false
	for _, st := range all {
		switch {
		case st.GetReal():
			grouped = true
		case open == nil || st.GetId() != open.GetId():
			others = append(others, newSiteCard(st, 0, nil))
		}
	}
	up, down := s.controllerUp(r.Context()), "Controller not responding"
	starting := false
	if id := siteIn(r.Context()); id != 0 {
		if _, answers := s.loopSays(r.Context()); answers {
			s.noteAnswer(id)
		} else if !s.started(id) {
			up, starting, down = false, true, _startingText
		} else {
			up = false
		}
	}
	connected := newServersView(*f)
	return page{
		Page: name, Title: title, DocsURL: docsIndexURL(s.cfg.DocsURL), NumbersURL: numbersURL(s.cfg.DocsURL),
		Shell: shell{
			Site: site, Type: kind, InSite: open != nil, Mode: tag, ModeLive: tagLive, Live: live, Fleet: f.Summary(), ControllerUp: up,
			DocsURL: docsIndexURL(s.cfg.DocsURL), SourceURL: s.cfg.SourceURL, Token: s.auth.token(sess),
			Others: others, Reals: reals, Grouped: grouped, ControllerDown: down, Starting: starting,
		},
		Connected: connected.Ready, ConnectedVerb: connected.ReadyVerb,
		settings: settings,
	}
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request, sess session) {
	p := s.newPage(r, sess, "overview", "Results", nil)
	res, two, err := s.lastResults(r.Context())
	switch {
	case err != nil:
		s.cfg.Logger.Printf("console: the last result: %v", err)
		p.Problem = "The inventory manager did not answer, so the last replay's result cannot be shown. Reload the page to try again."
	case res != nil:
		p.Result = newResultPage(res)
		p.CanCompare = two
	}
	if s.live() == nil {
		// A replay's own budget is on the page of the running replay.
		p.BudgetNow = s.budgetNow(r.Context())
	}
	s.render(w, r, http.StatusOK, s.pages["overview"], "layout", p)
}

func (s *Server) handleGPUs(w http.ResponseWriter, r *http.Request, sess session) {
	view := s.gpusView(r.Context())
	p := s.newPage(r, sess, "gpus", "GPUs", &view.fleet)
	p.Fleet = view
	p.AddServers = true
	s.render(w, r, http.StatusOK, s.pages["gpus"], "layout", p)
}

func (s *Server) handleGPUsLive(w http.ResponseWriter, r *http.Request, _ session) {
	p := page{DocsURL: docsIndexURL(s.cfg.DocsURL), Fleet: s.gpusView(r.Context())}
	s.render(w, r, http.StatusOK, s.pages["gpus"], "live", p)
}

func (s *Server) gpusView(ctx context.Context) gpusView {
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		return gpusView{Error: "The inventory manager is not answering."}
	}
	// "Lowest in the last replay", from the run the Overview shows.
	if res, err := s.lastResult(ctx); err != nil {
		s.cfg.Logger.Printf("console: the last result: %v", err)
	} else if res != nil {
		lowest := res.lowestLimits()
		for i := range f.Servers {
			for j := range f.Servers[i].GPUs {
				g := &f.Servers[i].GPUs[j]
				if mw, ok := lowest[gpuKey(g.Server, g.UUID)]; ok {
					g.Lowest = watts(mw)
				}
			}
		}
	}
	lr := s.live()
	s.markIdle(ctx, &f, lr)
	view := gpusView{fleet: f, AtRest: f.BelowFull == 0 && lr == nil && (siteIn(ctx) != 0 || !s.replayRunning(ctx))}
	if f.Mode() == _modeReal {
		settings, err := s.settings(ctx)
		if err != nil {
			s.cfg.Logger.Printf("console: list settings: %v", err)
		}
		state := limitStateOf(f, settings)
		view.Limits = newLimitsBar(f, state)
		if state == _limitsRecommended {
			view.Wants, view.WantsText = true, f.wantsText()
		}
	}
	return view
}

// markIdle sets which of f's GPUs are idle, for how long, and which have
// been released, from what the site controller's GET /status says. The
// time is site time while a replay is going: the real time at the
// replay's speed. When the controller does not answer, the GPUs keep what
// newFleet worked out from their use alone.
func (s *Server) markIdle(ctx context.Context, f *fleet, lr *liveRun) {
	var st struct {
		Settings struct {
			IdleBelowPct *float64 `json:"idle_below_pct"`
		} `json:"settings"`
		IdleGPUs []struct {
			UUID      string    `json:"uuid"`
			IdleSince time.Time `json:"idle_since"`
			Released  bool      `json:"released"`
		} `json:"idle_gpus"`
	}
	status, body, err := s.get(ctx, s.controllerStatusURL(ctx))
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &st) != nil || st.Settings.IdleBelowPct == nil {
		return
	}
	speed := 1.0
	if lr != nil && lr.run.GetSpeed() > 0 {
		speed = lr.run.GetSpeed()
	}
	type idle struct {
		since    time.Time
		released bool
	}
	idleGPUs := map[string]idle{}
	for _, g := range st.IdleGPUs {
		idleGPUs[g.UUID] = idle{since: g.IdleSince, released: g.Released}
	}
	now := s.cfg.Now()
	for i := range f.Servers {
		for j := range f.Servers[i].GPUs {
			g := &f.Servers[i].GPUs[j]
			if !g.HasSample {
				continue
			}
			g.Idle, g.IdleFor, g.Released = false, "", false
			if is, ok := idleGPUs[g.UUID]; ok {
				g.Idle, g.Released = true, is.released
				if hours := now.Sub(is.since).Hours() * speed; !is.since.IsZero() && hours >= 1.0/60 {
					g.IdleFor = duration(hours)
				}
			}
		}
	}
}

// idleBelowPct is the use, in percent, below which a GPU is idle: what the
// site controller's GET /status says, which is the stored
// controller.idle_below or else the value of its config file. When the
// controller does not say, it is the default.
func (s *Server) idleBelowPct(ctx context.Context) float64 {
	var st struct {
		Settings struct {
			IdleBelowPct *float64 `json:"idle_below_pct"`
		} `json:"settings"`
	}
	status, body, err := s.get(ctx, s.controllerStatusURL(ctx))
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &st) != nil || st.Settings.IdleBelowPct == nil {
		return report.DefaultIdleBelowPct
	}
	return *st.Settings.IdleBelowPct
}

// fleet reads the nodes and their GPUs from the inventory manager.
func (s *Server) fleet(ctx context.Context) (fleet, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.nodes.ListNodes(ctx, &inventoryv1.ListNodesRequest{})
	if err != nil {
		return fleet{}, err
	}
	return newFleet(resp.GetNodes()), nil
}

// controllerUp reports whether the site controller answers its /healthz.
func (s *Server) controllerUp(ctx context.Context) bool {
	status, _, err := s.get(ctx, s.cfg.ControllerURL+"/healthz")
	return err == nil && status == http.StatusOK
}

// reserveMargin is the points of charge the site controller's plan leaves
// in the batteries above their reserve: what the controller's GET /status
// says, which is the stored controller.reserve_margin or else the value of
// its config file. ok is false when the controller does not say.
func (s *Server) reserveMargin(ctx context.Context) (pct float64, ok bool) {
	var st struct {
		Settings struct {
			ReserveMarginPct *float64 `json:"reserve_margin_pct"`
		} `json:"settings"`
	}
	status, body, err := s.get(ctx, s.controllerStatusURL(ctx))
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &st) != nil || st.Settings.ReserveMarginPct == nil {
		return 0, false
	}
	return *st.Settings.ReserveMarginPct, true
}

// replayRunning reports whether the simulator is replaying a day: what its
// GET /state says. A simulator that does not answer is replaying nothing.
func (s *Server) replayRunning(ctx context.Context) bool {
	var state struct {
		Running bool `json:"running"`
	}
	status, body, err := s.get(ctx, s.cfg.SimulatorURL+"/state")
	if err != nil || status != http.StatusOK {
		return false
	}
	return json.Unmarshal(body, &state) == nil && state.Running
}

// get returns the status and the body of a GET of url.
func (s *Server) get(ctx context.Context, url string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, body, nil
}

// render writes a template. A template that fails writes nothing of
// itself: the browser gets an error instead of half a page.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, t *template.Template, name string, data any) {
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		s.cfg.Logger.Printf("console: template %s: %v", name, err)
		http.Error(w, "The page could not be made.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(inUse(r, buf.Bytes()))
}

// contextWithTimeout bounds one call made for a request.
func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}

// _numbersPage is the docs page behind "How these numbers are worked
// out".
const _numbersPage = "charging-site-numbers.md"

// _docsIndex is the page the "Docs" links open: the index of the docs.
const _docsIndex = "README.md"

// docsIndexURL is the address of the index under the docs.
func docsIndexURL(docs string) string {
	if docs == "" {
		return ""
	}
	return strings.TrimSuffix(docs, "/") + "/" + _docsIndex
}

// numbersURL is the address of that page under the docs.
func numbersURL(docs string) string {
	if docs == "" {
		return ""
	}
	return strings.TrimSuffix(docs, "/") + "/" + _numbersPage
}
