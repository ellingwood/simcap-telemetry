package server

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"math"
	"net/http"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/server/store"
)

//go:embed web/templates/*.html
var templatesFS embed.FS

//go:embed web/static
var staticFS embed.FS

var tmplFuncs = template.FuncMap{
	"ftime":  func(t time.Time) string { return t.Local().Format("Mon Jan 2 15:04") },
	"fclock": func(t time.Time) string { return t.Local().Format("15:04:05") },
	"fdur": func(d time.Duration) string {
		if d < time.Hour {
			return fmt.Sprintf("%dm", int(d.Minutes()))
		}
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	},
	"f0":  func(v float64) string { return fmt.Sprintf("%.0f", v) },
	"f1":  func(v float64) string { return fmt.Sprintf("%.1f", v) },
	"sub": func(a, b int) int { return a - b },
	"dictShotRow": func(sh store.Shot, types, clubs []string) any {
		return struct {
			Shot      store.Shot
			ShotTypes []string
			Clubs     []string
		}{sh, types, clubs}
	},
}

func (s *Server) tmpl(page string) *template.Template {
	return template.Must(template.New("layout.html").Funcs(tmplFuncs).
		ParseFS(templatesFS, "web/templates/layout.html", "web/templates/"+page))
}

func (s *Server) render(w http.ResponseWriter, page string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl(page).ExecuteTemplate(w, "layout.html", data); err != nil {
		s.log.Error("render failed", "page", page, "err", err)
	}
}

func (s *Server) renderPartial(w http.ResponseWriter, file, name string, data any) {
	t := template.Must(template.New(file).Funcs(tmplFuncs).ParseFS(templatesFS, "web/templates/"+file))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		s.log.Error("render partial failed", "file", file, "err", err)
	}
}

// ShotTypes are the curation options for shots.shot_type.
var ShotTypes = []string{"tee", "approach", "chip", "pitch", "bunker", "putt", "other"}

// ClubOptions are the standard GSPro club codes offered in curation selects.
var ClubOptions = []string{
	"DR", "3W", "4W", "5W", "7W", "2H", "3H", "4H", "5H",
	"2I", "3I", "4I", "5I", "6I", "7I", "8I", "9I",
	"PW", "GW", "SW", "LW", "PT",
}

func (s *Server) webRoutes(mux *http.ServeMux) {
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(mustSub(staticFS, "web/static"))))

	mux.HandleFunc("GET /{$}", s.handleLive)
	mux.HandleFunc("GET /partials/live", s.handleLivePartial)
	mux.HandleFunc("GET /sessions", s.handleSessions)
	mux.HandleFunc("GET /sessions/{id}", s.handleSessionDetail)
	mux.HandleFunc("POST /shots/{id}", s.handleShotUpdate)
	mux.HandleFunc("GET /clubs", s.handleClubs)
	mux.HandleFunc("GET /trends", s.handleTrends)
	mux.HandleFunc("GET /api/v1/trend", s.handleTrendData)
	s.roundRoutes(mux)
}

func mustSub(fsys embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

type livePage struct {
	Active    string
	Session   *store.Session
	Shots     []store.Shot
	ShotTypes []string
	Clubs     []string
}

func (s *Server) liveData(r *http.Request) (livePage, error) {
	ctx := r.Context()
	sess, err := s.store.OpenSession(ctx)
	if err != nil {
		return livePage{}, err
	}
	var shots []store.Shot
	if sess != nil {
		if shots, err = s.store.SessionShots(ctx, sess.ID); err != nil {
			return livePage{}, err
		}
		// Newest first for the live feed.
		for i, j := 0, len(shots)-1; i < j; i, j = i+1, j-1 {
			shots[i], shots[j] = shots[j], shots[i]
		}
	} else if shots, err = s.store.RecentShots(ctx, 10); err != nil {
		return livePage{}, err
	}
	return livePage{Active: "live", Session: sess, Shots: shots, ShotTypes: ShotTypes, Clubs: ClubOptions}, nil
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	data, err := s.liveData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, "live.html", data)
}

func (s *Server) handleLivePartial(w http.ResponseWriter, r *http.Request) {
	data, err := s.liveData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.renderPartial(w, "live.html", "live-feed", data)
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.store.Sessions(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, "sessions.html", struct {
		Active   string
		Sessions []store.Session
	}{"sessions", sessions})
}

type scatterShot struct {
	ID    string  `json:"id"`
	N     int     `json:"n"`
	Club  string  `json:"club"`
	Carry float64 `json:"carry"`
	HLA   float64 `json:"hla"`
	Ball  float64 `json:"ball"`
	Spin  float64 `json:"spin"`
	Excl  bool    `json:"excl"`
}

func (s *Server) handleSessionDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := s.store.Session(ctx, r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if sess == nil {
		http.NotFound(w, r)
		return
	}
	shots, err := s.store.SessionShots(ctx, sess.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var points []scatterShot
	for _, sh := range shots {
		if !sh.HasBall || sh.Excluded || sh.Carry <= 0 {
			continue
		}
		points = append(points, scatterShot{
			ID: sh.EventID, N: sh.ShotNumber, Club: sh.Club,
			Carry: round1(sh.Carry), HLA: round1(sh.HLA),
			Ball: round1(sh.BallSpeed), Spin: round1(sh.TotalSpin),
		})
	}
	pointsJSON, err := json.Marshal(points)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.render(w, "session.html", struct {
		Active     string
		Session    *store.Session
		Shots      []store.Shot
		PointsJSON template.JS
		ShotTypes  []string
		Clubs      []string
	}{"sessions", sess, shots, template.JS(pointsJSON), ShotTypes, ClubOptions})
}

func (s *Server) handleShotUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := s.store.UpdateShotCuration(r.Context(), id,
		r.Form.Get("club_norm"), r.Form.Get("shot_type"), r.Form.Get("excluded") != "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sh, err := s.store.GetShot(r.Context(), id)
	if err != nil || sh == nil {
		http.Error(w, "shot not found", http.StatusNotFound)
		return
	}
	s.renderPartial(w, "session.html", "shot-row", struct {
		Shot      store.Shot
		ShotTypes []string
		Clubs     []string
	}{*sh, ShotTypes, ClubOptions})
}

func (s *Server) handleClubs(w http.ResponseWriter, r *http.Request) {
	stats, err := s.store.ClubStats(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var maxCarry float64
	for _, st := range stats {
		maxCarry = math.Max(maxCarry, st.CarryP75)
	}
	s.render(w, "clubs.html", struct {
		Active   string
		Stats    []store.ClubStat
		MaxCarry float64
	}{"clubs", stats, maxCarry})
}

func (s *Server) handleTrends(w http.ResponseWriter, r *http.Request) {
	clubs, err := s.store.AllClubs(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	selected := r.URL.Query().Get("club")
	if selected == "" && len(clubs) > 0 {
		selected = clubs[0]
	}
	s.render(w, "trends.html", struct {
		Active   string
		Clubs    []string
		Selected string
	}{"trends", clubs, selected})
}

func (s *Server) handleTrendData(w http.ResponseWriter, r *http.Request) {
	club := r.URL.Query().Get("club")
	points, err := s.store.ClubTrend(r.Context(), club)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp := struct {
		Times   []int64   `json:"times"`
		Medians []float64 `json:"medians"`
		Counts  []int     `json:"counts"`
	}{Times: []int64{}, Medians: []float64{}, Counts: []int{}}
	for _, p := range points {
		resp.Times = append(resp.Times, p.At.Unix())
		resp.Medians = append(resp.Medians, round1(p.Median))
		resp.Counts = append(resp.Counts, p.Count)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
