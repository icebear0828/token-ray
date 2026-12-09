package web

import (
	"ai-flight-dashboard/internal/dashboard"
	"ai-flight-dashboard/internal/db"
	"ai-flight-dashboard/internal/model"
	"encoding/json"
	"net/http"
	"strings"
)

func handleDevices(w http.ResponseWriter, r *http.Request, database *db.DB, token string, statsCache *dashboard.StatsCache) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		payload, etag, err := statsCache.GetDeviceSummariesJSON(database.QueryDeviceSummaries)
		if err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "no-cache")
		if ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodHead && acceptsGzip(r.Header.Get("Accept-Encoding")) {
			if gz, gzErr := statsCache.GetDeviceSummariesGzip(payload, etag); gzErr == nil && len(gz) > 0 {
				w.Header().Set("Content-Encoding", "gzip")
				if etag != "" && !strings.HasPrefix(etag, "W/") {
					w.Header().Set("ETag", "W/"+etag)
				}
				_, _ = w.Write(gz)
				return
			}
		}
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
		return
	}

	if r.Method == http.MethodDelete {
		authMiddleware(token, func(w http.ResponseWriter, r *http.Request) {
			deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
			if deviceID == "" {
				http.Error(w, "Bad request", http.StatusBadRequest)
				return
			}
			changed, err := database.SupersedeDevice(deviceID)
			if err != nil {
				http.Error(w, "Internal Server Error", http.StatusInternalServerError)
				return
			}
			statsCache.Clear()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(model.DeviceSupersedeResponse{
				DeviceID:        deviceID,
				SupersededCount: changed,
			})
		})(w, r)
		return
	}

	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

func handleDeviceAlias(w http.ResponseWriter, r *http.Request, database *db.DB, statsCache *dashboard.StatsCache) {
	if r.Method == http.MethodPost {
		var req struct {
			DeviceID    string `json:"device_id"`
			DisplayName string `json:"display_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.DeviceID) == "" || strings.TrimSpace(req.DisplayName) == "" {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		if err := database.SetDeviceAlias(req.DeviceID, req.DisplayName); err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		statsCache.Clear()
		w.WriteHeader(http.StatusOK)
		return
	}

	if r.Method == http.MethodDelete {
		deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
		if deviceID == "" {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		if _, err := database.DeleteDeviceAlias(deviceID); err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		statsCache.Clear()
		w.WriteHeader(http.StatusOK)
		return
	}

	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}
