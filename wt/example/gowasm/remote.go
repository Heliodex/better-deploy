package main

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/heliodex/better-deploy/wt/packages/v2/app"
	"wt.example/gowasm/shared"
)

// maxBody caps the size of a remote function request body.
const maxBody = 4 << 10

// HandleRemoteFunc registers POST /api/<Name> on mux. It decodes the JSON request, validates it, calls the callback and checks the response before writing it as JSON.
func HandleRemoteFunc[ReqType, ResType shared.Data](mux *http.ServeMux, f shared.RemoteFunc[ReqType, ResType]) {
	mux.HandleFunc("POST /api/"+f.Name, func(w http.ResponseWriter, r *http.Request) {
		var in ReqType
		if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&in); err != nil {
			app.WriteError(w, http.StatusBadRequest, "failed to decode request")

			return
		}

		if err := in.Validate(); err != nil {
			app.WriteError(w, http.StatusBadRequest, err.Error())

			return
		}

		out := f.Callback(in)
		if err := out.Validate(); err != nil {
			app.WriteError(w, http.StatusInternalServerError, "invalid response: "+err.Error())

			return
		}

		body, err := json.Marshal(out)
		if err != nil {
			app.WriteError(w, http.StatusInternalServerError, "failed to encode response")

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
}
