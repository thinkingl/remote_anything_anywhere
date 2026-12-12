package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
)

// consoleEndpoint discovers a running node's console from its endpoint file.
//
// The CLI talks to the daemon rather than opening the data itself: that is what
// lets pairing, and eventually every management action, happen without
// stopping the service.
func consoleEndpoint(layout paths.Layout) (string, string, error) {
	raw, err := os.ReadFile(layout.EndpointFile)
	if err != nil {
		return "", "", fmt.Errorf("no running node found (%s); start it with `raa serve`", layout.EndpointFile)
	}
	var ep struct {
		Console string `json:"console"`
	}
	if err := json.Unmarshal(raw, &ep); err != nil || ep.Console == "" {
		return "", "", fmt.Errorf("endpoint file has no console address")
	}
	token, err := os.ReadFile(layout.ConsoleTokenFile)
	if err != nil {
		return "", "", fmt.Errorf("read console token: %w", err)
	}
	return "http://" + ep.Console, strings.TrimSpace(string(token)), nil
}

var consoleHTTP = &http.Client{Timeout: 30 * time.Second}

func consoleGet(url, token string) (int, map[string]any, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-RAA-Token", token)
	return consoleDo(req)
}

func consolePost(url, token, body string) (int, map[string]any, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewBufferString(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-RAA-Token", token)
	req.Header.Set("Content-Type", "application/json")
	return consoleDo(req)
}

func consoleDo(req *http.Request) (int, map[string]any, error) {
	resp, err := consoleHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, nil
}
