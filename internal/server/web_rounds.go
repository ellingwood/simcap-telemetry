package server

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/austinellingwood/simcap-telemetry/internal/server/rounds"
	"github.com/austinellingwood/simcap-telemetry/internal/server/store"
)

// Round-metadata enums mirror simhandicap-v2's rounds table.
var (
	PuttingModes  = []string{"putt_all", "gimme_5", "auto_2putt"}
	PinPlacements = []string{"thu", "fri", "sat", "sun"}
	Winds         = []string{"off", "light", "strong"}
	MulliganOpts  = []string{"off", "on"}
)

func (s *Server) roundRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /rounds", s.handleRounds)
	mux.HandleFunc("POST /sessions/{id}/rounds", s.handleRoundCreate)
	mux.HandleFunc("GET /rounds/{id}/build", s.handleRoundBuild)
	mux.HandleFunc("POST /rounds/{id}/holes/{n}", s.handleHoleUpdate)
	mux.HandleFunc("POST /rounds/{id}/split", s.handleRoundSplit)
	mux.HandleFunc("POST /rounds/{id}/merge", s.handleRoundMerge)
	mux.HandleFunc("POST /rounds/{id}/mulligan", s.handleRoundMulligan)
	mux.HandleFunc("POST /rounds/{id}/meta", s.handleRoundMeta)
	mux.HandleFunc("POST /rounds/{id}/confirm", s.handleRoundConfirm)
	mux.HandleFunc("POST /rounds/{id}/delete", s.handleRoundDelete)
}

func (s *Server) handleRounds(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.Rounds(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, "rounds.html", struct {
		Active string
		Rounds []store.Round
	}{"rounds", list})
}

// handleRoundCreate builds a draft round from the heuristic segmentation
// of a session and jumps into the builder.
func (s *Server) handleRoundCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sessionID := r.PathValue("id")
	sess, err := s.store.Session(ctx, sessionID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if sess == nil {
		http.NotFound(w, r)
		return
	}
	shots, err := s.store.SessionShots(ctx, sessionID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	infos, err := s.store.SessionPlayerInfos(ctx, sessionID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	segs := rounds.Suggest(shots, infos)
	if len(segs) == 0 {
		http.Error(w, "session has no shots to build a round from", http.StatusBadRequest)
		return
	}
	id, err := s.store.CreateRound(ctx, sessionID, sess.StartedAt, rounds.EventIDs(segs), rounds.ParGuesses(segs))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/rounds/"+id+"/build", http.StatusSeeOther)
}

type roundBuildPage struct {
	Active        string
	Round         *store.Round
	Holes         []store.RoundHole
	ScoredHoles   int
	GrossSoFar    int
	PuttingModes  []string
	PinPlacements []string
	Winds         []string
	MulliganOpts  []string
}

func (s *Server) handleRoundBuild(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	round, err := s.store.GetRound(ctx, r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if round == nil {
		http.NotFound(w, r)
		return
	}
	holes, err := s.store.RoundHoles(ctx, round.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	page := roundBuildPage{
		Active: "rounds", Round: round, Holes: holes,
		PuttingModes: PuttingModes, PinPlacements: PinPlacements,
		Winds: Winds, MulliganOpts: MulliganOpts,
	}
	for _, h := range holes {
		if h.Score > 0 {
			page.ScoredHoles++
			page.GrossSoFar += h.Score
		}
	}
	s.render(w, "round_build.html", page)
}

func (s *Server) redirectToBuild(w http.ResponseWriter, r *http.Request, roundID string) {
	http.Redirect(w, r, "/rounds/"+roundID+"/build", http.StatusSeeOther)
}

// draftRound loads the round and rejects edits to confirmed rounds.
func (s *Server) draftRound(w http.ResponseWriter, r *http.Request) *store.Round {
	round, err := s.store.GetRound(r.Context(), r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil
	}
	if round == nil {
		http.NotFound(w, r)
		return nil
	}
	if round.Status != "draft" {
		http.Error(w, "round is "+round.Status+", not editable", http.StatusConflict)
		return nil
	}
	return round
}

func (s *Server) handleHoleUpdate(w http.ResponseWriter, r *http.Request) {
	round := s.draftRound(w, r)
	if round == nil {
		return
	}
	hole, _ := strconv.Atoi(r.PathValue("n"))
	par, _ := strconv.Atoi(r.FormValue("par"))
	score, _ := strconv.Atoi(r.FormValue("score"))
	putts, _ := strconv.Atoi(r.FormValue("putts"))
	if err := s.store.UpdateHole(r.Context(), round.ID, hole, par, score, putts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.redirectToBuild(w, r, round.ID)
}

func (s *Server) handleRoundSplit(w http.ResponseWriter, r *http.Request) {
	round := s.draftRound(w, r)
	if round == nil {
		return
	}
	eventID := r.FormValue("event_id")
	if eventID == "" {
		http.Error(w, "event_id required", http.StatusBadRequest)
		return
	}
	if err := s.store.SplitHole(r.Context(), round.ID, eventID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.redirectToBuild(w, r, round.ID)
}

func (s *Server) handleRoundMerge(w http.ResponseWriter, r *http.Request) {
	round := s.draftRound(w, r)
	if round == nil {
		return
	}
	hole, _ := strconv.Atoi(r.FormValue("hole"))
	if err := s.store.MergeHole(r.Context(), round.ID, hole); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.redirectToBuild(w, r, round.ID)
}

func (s *Server) handleRoundMulligan(w http.ResponseWriter, r *http.Request) {
	round := s.draftRound(w, r)
	if round == nil {
		return
	}
	eventID := r.FormValue("event_id")
	on := r.FormValue("mulligan") == "1"
	if err := s.store.SetMulligan(r.Context(), round.ID, eventID, on); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.redirectToBuild(w, r, round.ID)
}

func (s *Server) handleRoundMeta(w http.ResponseWriter, r *http.Request) {
	round := s.draftRound(w, r)
	if round == nil {
		return
	}
	rating, _ := strconv.ParseFloat(r.FormValue("course_rating"), 64)
	slope, _ := strconv.ParseFloat(r.FormValue("slope"), 64)
	meta := store.RoundMeta{
		CourseID:     r.FormValue("course_id"),
		CourseName:   r.FormValue("course_name"),
		TeeName:      r.FormValue("tee_name"),
		CourseRating: rating,
		Slope:        slope,
		PuttingMode:  r.FormValue("putting_mode"),
		PinPlacement: r.FormValue("pin_placement"),
		Wind:         r.FormValue("wind"),
		Mulligans:    r.FormValue("mulligans"),
	}
	if err := s.store.UpdateRoundMeta(r.Context(), round.ID, meta); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.redirectToBuild(w, r, round.ID)
}

func (s *Server) handleRoundConfirm(w http.ResponseWriter, r *http.Request) {
	round := s.draftRound(w, r)
	if round == nil {
		return
	}
	if err := s.store.ConfirmRound(r.Context(), round.ID); err != nil {
		http.Error(w, fmt.Sprintf("cannot confirm: %v", err), http.StatusBadRequest)
		return
	}
	s.redirectToBuild(w, r, round.ID)
}

func (s *Server) handleRoundDelete(w http.ResponseWriter, r *http.Request) {
	round := s.draftRound(w, r)
	if round == nil {
		return
	}
	if err := s.store.DeleteRound(r.Context(), round.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/rounds", http.StatusSeeOther)
}
