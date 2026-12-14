// Package console is WattPlane's web console: pages made on the server
// from what the inventory manager, the simulator and the site controller
// answer. It keeps nothing of its own.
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
	"time"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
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
	// DocsURL is where the "Docs" links lead.
	DocsURL string
	// Timeout bounds one call to another program. Zero means 3 seconds.
	Timeout time.Duration
	// HTTPClient makes the calls to the simulator and the controller. Nil
	// means http.DefaultClient.
	HTTPClient *http.Client
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Logger receives one line per failed call. Nil means log.Default().
	Logger *log.Logger
}

// Server serves the console's pages.
type Server struct {
	cfg   Config
	nodes NodeLister
	auth  *auth
	pages map[string]*template.Template
	// signIn is the one page without the shell.
	signIn *template.Template
	static http.Handler
}

// New returns a console that reads the fleet from nodes.
func New(nodes NodeLister, cfg Config) (*Server, error) {
	switch {
	case nodes == nil:
		return nil, errors.New("console: no inventory manager")
	case cfg.Email == "":
		return nil, errors.New("console: no sign-in email")
	case len(cfg.SessionKey) < 32:
		return nil, errors.New("console: the session key must be at least 32 bytes")
	}
	if _, err := bcrypt.Cost(cfg.PasswordHash); err != nil {
		return nil, fmt.Errorf("console: the password hash is not a bcrypt hash: %w", err)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 3 * time.Second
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

	s := &Server{
		cfg:   cfg,
		nodes: nodes,
		auth:  newAuth(cfg.Email, cfg.PasswordHash, cfg.SessionKey, cfg.Now),
		pages: map[string]*template.Template{},
	}
	for _, page := range []string{"overview", "gpus", "later"} {
		t, err := template.ParseFS(_templateFiles, "templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, fmt.Errorf("console: %w", err)
		}
		s.pages[page] = t
	}
	var err error
	if s.signIn, err = template.ParseFS(_templateFiles, "templates/sign-in.html"); err != nil {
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
//	GET  /           Overview
//	GET  /gpus       GPUs
//	GET  /gpus/live  the part of GPUs that reloads
//	GET  /replay     Replay, not built yet
//	GET  /settings   Settings, not built yet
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
	mux.Handle("GET /{$}", s.signedIn(s.handleOverview))
	mux.Handle("GET /gpus", s.signedIn(s.handleGPUs))
	mux.Handle("GET /gpus/live", s.signedIn(s.handleGPUsLive))
	mux.Handle("GET /replay", s.signedIn(s.later("replay", "Replay")))
	mux.Handle("GET /settings", s.signedIn(s.later("settings", "Settings")))
	// Every other path needs a session too, before it is not found.
	mux.Handle("/", s.signedIn(func(w http.ResponseWriter, r *http.Request, _ session) {
		http.NotFound(w, r)
	}))
	return headers(mux)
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
		next(w, r, sess)
	})
}

// signInPage is what the sign-in template shows.
type signInPage struct {
	DocsURL string
	Token   string
	Email   string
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
	page := signInPage{DocsURL: s.cfg.DocsURL, Token: s.auth.visitorToken(w, r), Email: email, Error: problem}
	s.render(w, status, s.signIn, "sign-in.html", page)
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
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleSignOut(w http.ResponseWriter, r *http.Request, sess session) {
	s.auth.end(w, r, sess)
	http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
}

// shell is what the sidebar and the top bar show on every page.
type shell struct {
	Site string
	// Fleet is the line under the site's name, such as "8 GPUs on 2
	// servers".
	Fleet        string
	ControllerUp bool
	DocsURL      string
	// Token is the session's token, for the forms.
	Token string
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
	// Fleet is set on the GPUs page.
	Fleet gpusView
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
	return page{
		Page: name, Title: title, DocsURL: s.cfg.DocsURL,
		Shell: shell{
			Site: DefaultSiteName, Fleet: f.Summary(), ControllerUp: s.controllerUp(r.Context()),
			DocsURL: s.cfg.DocsURL, Token: s.auth.token(sess),
		},
	}
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request, sess session) {
	s.render(w, http.StatusOK, s.pages["overview"], "layout", s.newPage(r, sess, "overview", "Overview", nil))
}

// later serves a page of the sidebar that a later step builds.
func (s *Server) later(name, title string) func(http.ResponseWriter, *http.Request, session) {
	return func(w http.ResponseWriter, r *http.Request, sess session) {
		s.render(w, http.StatusOK, s.pages["later"], "layout", s.newPage(r, sess, name, title, nil))
	}
}

func (s *Server) handleGPUs(w http.ResponseWriter, r *http.Request, sess session) {
	view := s.gpusView(r.Context())
	p := s.newPage(r, sess, "gpus", "GPUs", &view.fleet)
	p.Fleet = view
	s.render(w, http.StatusOK, s.pages["gpus"], "layout", p)
}

func (s *Server) handleGPUsLive(w http.ResponseWriter, r *http.Request, _ session) {
	p := page{DocsURL: s.cfg.DocsURL, Fleet: s.gpusView(r.Context())}
	s.render(w, http.StatusOK, s.pages["gpus"], "live", p)
}

func (s *Server) gpusView(ctx context.Context) gpusView {
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		return gpusView{Error: "The inventory manager is not answering."}
	}
	return gpusView{fleet: f, AtRest: f.BelowFull == 0 && !s.replayRunning(ctx)}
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
func (s *Server) render(w http.ResponseWriter, status int, t *template.Template, name string, data any) {
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		s.cfg.Logger.Printf("console: template %s: %v", name, err)
		http.Error(w, "The page could not be made.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
