package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/syncjobs"
	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

// syncJobsHandler lists and stops the publishes and privacy checks that run in
// this server. The jobs outlive the page that started them, so any page can
// show and stop them.
type syncJobsHandler struct {
	jobs *syncjobs.Registry
}

func (h *syncJobsHandler) register(mux *http.ServeMux) {
	mux.HandleFunc(schemaroute.LocalListSyncJobs.MuxPattern(), h.handleList)
	mux.HandleFunc(schemaroute.LocalCancelSyncJob.MuxPattern(), h.handleCancel)
}

func (h *syncJobsHandler) handleList(w http.ResponseWriter, _ *http.Request) {
	response := h.jobs.List()
	if err := response.Validate(); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "list the running jobs: "+err.Error(), "")
		return
	}
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	_ = json.NewEncoder(w).Encode(response)
}

func (h *syncJobsHandler) handleCancel(w http.ResponseWriter, r *http.Request) {
	switch err := h.jobs.Stop(r.Context(), r.PathValue("sessionId")); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, syncjobs.ErrNotFound):
		refuseSyncJob(w, schema.SyncJobErrorNotFound, "nothing is running for this session; read what it published from "+schemaroute.LocalListPublications.Pattern())
	default:
		// The page that asked left. The job is stopped all the same.
	}
}

// refuseSyncJob answers with a code from the schema's closed set and the status
// the schema declares for it.
func refuseSyncJob(w http.ResponseWriter, code schema.SyncJobErrorCode, message string) {
	writeAPIError(w, code.HTTPStatus(), message, code.String())
}
