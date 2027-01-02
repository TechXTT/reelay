package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/TechXTT/reelay/internal/model"
	"github.com/TechXTT/reelay/internal/store"
)

// titleRequest stands for a whole movie or series where a Jellyfin request is
// expected, so that titles added in Reelay get the same diagnostics, retries and
// release selection. It has no ID and no user.
func (s *Server) titleRequest(ctx context.Context, mediaType string, id int64) (model.MediaRequest, error) {
	request := model.MediaRequest{MediaType: mediaType, SubjectType: mediaType, SubjectID: id, Seasons: []int{}}
	var err error

	if mediaType == "movie" {
		var movie model.Movie
		movie, err = s.store.Movies().Get(ctx, id)
		request.TMDBID, request.Title, request.Year, request.RequestedAt = movie.TMDBID, movie.Title, movie.Year, movie.AddedAt
	} else {
		var series model.Series
		series, err = s.store.Series().Get(ctx, id)
		request.TMDBID, request.Title, request.Year, request.RequestedAt = series.TMDBID, series.Title, series.Year, series.AddedAt
	}
	if errors.Is(err, store.ErrNotFound) {
		return request, NotFound("%s %d not found", mediaType, id)
	}
	return request, err
}

// forTitle serves {id} of the given media type through a request handler.
func (s *Server) forTitle(mediaType string, serve func(http.ResponseWriter, *http.Request, model.MediaRequest) error) handler {
	return withID(func(w http.ResponseWriter, r *http.Request, id int64) error {
		request, err := s.titleRequest(r.Context(), mediaType, id)
		if err != nil {
			return err
		}
		return serve(w, r, request)
	})
}

func (s *Server) titleAction(w http.ResponseWriter, r *http.Request, request model.MediaRequest) error {
	body, err := decodeJSON[requestActionRequest](r)
	if err != nil {
		return err
	}
	if s.engine == nil {
		return Unavailable("engine is unavailable")
	}
	retried := 0
	switch body.Action {
	case "retry":
		retried, err = s.retryRequest(r.Context(), request)
	case "retry_import":
		retried, err = s.retryImports(r.Context(), request)
	default:
		return BadRequest("action must be retry or retry_import")
	}
	if err != nil {
		return err
	}
	s.publishRequestsUpdated("", "")
	return reply(w, r, http.StatusOK, map[string]any{"action": body.Action, "retried": retried})
}
