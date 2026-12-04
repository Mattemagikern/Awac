package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/Mattemagikern/awac/internal/api"
)

func (d *Daemon) listen(ctx context.Context, socket string) (*http.Server, error) {
	if conn, err := net.DialTimeout("unix", socket, time.Second); err == nil {
		conn.Close()
		return nil, fmt.Errorf("awac daemon already running (%s)", socket)
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		ln.Close()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/snapshot", d.handleSnapshot)
	mux.HandleFunc("GET /v1/events", d.handleEvents)
	mux.HandleFunc("POST /v1/read", d.handleRead)
	mux.HandleFunc("POST /v1/read-sections", d.handleReadSections)
	mux.HandleFunc("POST /v1/scan", func(w http.ResponseWriter, r *http.Request) {
		d.RequestScan()
		writeJSON(w, struct{}{})
	})
	mux.HandleFunc("POST /v1/pause/toggle", func(w http.ResponseWriter, r *http.Request) {
		d.TogglePause()
		writeJSON(w, struct{}{})
	})
	mux.HandleFunc("POST /v1/pause", func(w http.ResponseWriter, r *http.Request) {
		var req api.PauseRequest
		if decode(w, r, &req) {
			d.Pause(req.Until)
			writeJSON(w, struct{}{})
		}
	})
	mux.HandleFunc("POST /v1/resume", func(w http.ResponseWriter, r *http.Request) {
		d.Resume()
		writeJSON(w, struct{}{})
	})
	mux.HandleFunc("POST /v1/unread", func(w http.ResponseWriter, r *http.Request) {
		var req api.ReadRequest
		if decode(w, r, &req) {
			reply(w, d.Unread(req.Key))
		}
	})
	mux.HandleFunc("POST /v1/undo", func(w http.ResponseWriter, r *http.Request) {
		reply(w, d.Undo())
	})
	mux.HandleFunc("POST /v1/pin", func(w http.ResponseWriter, r *http.Request) {
		var req api.PinRequest
		if decode(w, r, &req) {
			reply(w, d.Pin(req.Ref, req.Note))
		}
	})
	mux.HandleFunc("POST /v1/unpin", func(w http.ResponseWriter, r *http.Request) {
		var req api.PinRequest
		if decode(w, r, &req) {
			reply(w, d.Unpin(req.Ref))
		}
	})
	mux.HandleFunc("POST /v1/pin/move", func(w http.ResponseWriter, r *http.Request) {
		var req api.PinRequest
		if decode(w, r, &req) {
			reply(w, d.MovePin(req.Ref, req.Delta))
		}
	})

	srv := &http.Server{
		Handler:     mux,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("server: %v", err)
		}
	}()
	return srv, nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write response: %v", err)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, struct{}{})
}

func (d *Daemon) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, d.Snapshot())
}

func (d *Daemon) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	ch, unsubscribe := d.subscribe()
	defer unsubscribe()
	enc := json.NewEncoder(w)
	for {
		select {
		case <-r.Context().Done():
			return
		case snap := <-ch:
			if err := enc.Encode(snap); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (d *Daemon) handleRead(w http.ResponseWriter, r *http.Request) {
	var req api.ReadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	url, err := d.Read(req.Key)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, api.ReadResponse{URL: url})
}

func (d *Daemon) handleReadSections(w http.ResponseWriter, r *http.Request) {
	var req api.ReadSectionsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := d.ReadSections(req.Modes...); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, struct{}{})
}
