package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPartyControllerHandoff(t *testing.T) {
	h, err := preparedHost(t.TempDir(), t.TempDir())
	must(t, err)
	server := httptest.NewServer(h.handler())
	var links []Link
	for _, name := range []string{"Ada", "Bao", "Cem", "Dia"} {
		l := Link{Host: server.URL, Credential: token(), Name: name, Event: h.E.ID}
		must(t, call("POST", server.URL+"/join", "", l, &l.ID))
		links = append(links, l)
	}
	if call("POST", server.URL+"/presence", token(), readiness{}, nil) == nil {
		t.Fatal("unauthorized presence")
	}
	op := func(action Action) error { h.mu.Lock(); defer h.mu.Unlock(); return h.act(action) }
	must(t, op(Action{Op: "strict", Enabled: true}))
	if op(Action{Op: "spin"}) == nil {
		t.Fatal("offline player ignored")
	}
	alias := h.E.Games[0].Alias
	report := readiness{Version: "test-private", Platform: "test", Free: 42, CacheFree: 42, Fit: map[string]string{alias: pass}, Games: map[string]Status{alias: {Have: 9, Total: 10}}}
	for i, l := range links {
		if i == 1 {
			report.Games[alias] = Status{Have: 10, Total: 10}
		}
		must(t, call("POST", server.URL+"/presence", l.Credential, report, nil))
	}
	if op(Action{Op: "spin"}) == nil {
		t.Fatal("interrupted transfer ignored")
	}
	must(t, call("POST", server.URL+"/presence", links[0].Credential, report, nil))
	must(t, op(Action{Op: "spin"}))
	if h.E.Selected != alias {
		t.Fatal("ineligible game")
	}
	server.Close()
	h.E.Until = now() - 1
	must(t, h.advance())
	must(t, op(Action{Op: "practice", Seconds: 180}))
	deadline := h.E.Until
	dir, err := h.archive("export", t.TempDir())
	must(t, err)
	h, err = loadHost(t.TempDir(), t.TempDir())
	must(t, err)
	_, err = h.archive("restore", dir)
	must(t, err)
	h, err = loadHost(h.dir, h.storage)
	must(t, err)
	server = httptest.NewServer(h.handler())
	defer server.Close()
	for _, l := range links {
		var id, signature string
		nonce := token()
		must(t, call("GET", server.URL+"/resume?id="+l.ID+"&nonce="+nonce, "", nil, &signature))
		if signature != proof(l.Credential, nonce) {
			t.Fatal("invalid controller proof")
		}
		must(t, call("POST", server.URL+"/join", "", l, &id))
		if id != l.ID {
			t.Fatal("lost seat")
		}
		var v View
		must(t, call("GET", server.URL+"/event", l.Credential, nil, &v))
		b, _ := json.Marshal(v)
		if v.Until != deadline || v.Phase != "practice" || len(v.Players) != 4 || strings.Contains(string(b), "test-private") {
			t.Fatal("invalid recovery")
		}
	}
	for _, action := range []Action{{Op: "skipTimer"}, {Op: "match"}, {Op: "win", Team: 1}, {Op: "undo"}, {Op: "win", Team: 2}, {Op: "next"}} {
		must(t, op(action))
	}
	if len(h.E.History) != 1 || h.E.History[0].Team != 2 {
		t.Fatal(h.E.History)
	}
	for _, l := range links {
		var v View
		must(t, call("GET", server.URL+"/event", l.Credential, nil, &v))
		total := 0
		for _, p := range v.Players {
			total += p.Points
			if p.Team != 0 {
				t.Fatal("team retained")
			}
		}
		if total != 2 || v.Round != 2 {
			t.Fatal("bad score")
		}
	}
}
func TestInvalidBackup(t *testing.T) {
	h, err := preparedHost(t.TempDir(), t.TempDir())
	must(t, err)
	dir, err := h.archive("export", t.TempDir())
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, "blocks", h.E.Games[0].Packages["web"].Chunks[0]), []byte("broken"), 0600))
	empty, err := loadHost(t.TempDir(), t.TempDir())
	must(t, err)
	id := empty.E.ID
	if _, err = empty.archive("restore", dir); err == nil || empty.E.ID != id || empty.preparing {
		t.Fatal("corrupt event applied")
	}
}
func TestStudioScan(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "run.exe"), []byte("fixture"), 0600))
	list, err := candidates(dir)
	must(t, err)
	if len(list) != 1 || list[0] != "run.exe" {
		t.Fatal(list)
	}
}

func TestPauseAndResumeEventDownload(t *testing.T) {
	storage := t.TempDir()
	h, err := preparedHost(t.TempDir(), storage)
	must(t, err)
	h.transfer, err = openPreshare(t.TempDir())
	must(t, err)
	loopbackTransport(h.transfer)
	cleanupTestSync(t, h.transfer)
	server := httptest.NewServer(h.handler())
	defer server.Close()
	c := &Client{cache: t.TempDir(), verified: map[string]bool{}, status: map[string]Status{}}
	c.internet, err = openPreshare(c.cache)
	must(t, err)
	loopbackTransport(c.internet)
	cleanupTestSync(t, c.internet)
	c.link = Link{Event: h.E.ID, Host: server.URL, Credential: token(), Name: "Tester"}
	must(t, call("POST", server.URL+"/join", "", c.link, &c.link.ID))
	c.internet.settings.Limits.Paused = true
	c.internet.settings.Limits.Priority = h.E.Games[0].Alias
	c.internet.settings.Limits.Auto = true
	c.syncOnce()
	cfg, err := c.internet.configuration()
	must(t, err)
	if len(cfg.Folders) != 1 || !cfg.Folders[0].Paused {
		t.Fatal("folder still receiving")
	}
	if cfg.Folders[0].PullerDelayS != 0 || cfg.Folders[0].Copiers != 4 {
		t.Fatal("unexpected snapshot transfer settings")
	}
	for _, s := range c.status {
		if s.Have != 0 {
			t.Fatal("pause ignored")
		}
	}
	c.internet.mu.Lock()
	c.internet.settings.Limits.Paused = false
	err = c.internet.save()
	c.internet.mu.Unlock()
	must(t, err)
	c.limitMatch(true)
	cfg, err = c.internet.configuration()
	must(t, err)
	if cfg.Options.MaxRecvKbps != 256 || cfg.Options.MaxSendKbps != 128 || !cfg.Options.LimitBandwidthInLan {
		t.Fatal("missing match limits")
	}
	c.limitMatch(false)
	deadline := time.Now().Add(75 * time.Second)
	for time.Now().Before(deadline) {
		c.syncOnce()
		if c.catalogRevision != "" {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal(c.status)
}

func TestLobbyConnectionVisibility(t *testing.T) {
	h, e := preparedHost(t.TempDir(), t.TempDir())
	must(t, e)
	auth := token()
	id, e := h.join("Ada", auth)
	must(t, e)
	other, e := h.join("Bao", token())
	must(t, e)
	stale, e := h.join("Cem", token())
	must(t, e)
	h.reports = map[string]readiness{
		id:    {At: now(), Latency: 0},
		other: {At: now(), Remote: true, Route: "public", Latency: 38, Version: "private-version"},
		stale: {At: now() - 16000, Latency: 92},
	}
	srv := httptest.NewServer(h.handler())
	defer srv.Close()
	for _, tc := range []struct {
		path, credential string
		visible          bool
	}{
		{"/event", "", false}, {"/event?lobby=1", "", false}, {"/event?lobby=1", "bad", false}, {"/event?lobby=1", auth, true},
	} {
		var v View
		must(t, call("GET", srv.URL+tc.path, tc.credential, nil, &v))
		if !tc.visible {
			if len(v.Connections) > 0 {
				t.Fatal("exposed lobby connections")
			}
			continue
		}
		if len(v.Connections) != 2 || v.Connections[id].Route != "lan" || v.Connections[other] != (lobbyConnection{"public", 38}) {
			t.Fatal(v.Connections)
		}
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), "private-version") {
			t.Fatal("exposed private report")
		}
	}
}

func TestMatchBandwidthSettings(t *testing.T) {
	cache := t.TempDir()
	must(t, saveJSON(filepath.Join(cache, "preshare", "settings.json"), map[string]any{"Limits": map[string]any{"Auto": true, "Up": 64}}))
	p, err := openPreshare(cache)
	must(t, err)
	if l := p.settings.Limits; l.MatchDown != 256 || l.MatchUp != 128 || l.Up != 64 {
		t.Fatal(l)
	}
	mux := http.NewServeMux()
	a := App{client: &Client{cache: cache}, internet: p}
	a.partyLocal(mux)
	post := func(body string) int {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/downloads", strings.NewReader(body)))
		return rec.Code
	}
	if post(`{"Set":{"Auto":true,"Down":4096,"Up":64,"MatchDown":768,"MatchUp":0}}`) != 200 {
		t.Fatal("save failed")
	}
	for _, bad := range []string{`{"Set":{"MatchDown":-1}}`, `{"Set":{"MatchUp":1000001}}`} {
		if post(bad) == 200 {
			t.Fatal("accepted invalid cap")
		}
	}
	p, err = openPreshare(cache)
	must(t, err)
	must(t, p.identity())
	if p.settings.Limits.MatchUp != 0 {
		t.Fatal("explicit zero lost")
	}
	check := func(down, up int) {
		t.Helper()
		cfg, err := p.configuration()
		must(t, err)
		if cfg.Options.MaxRecvKbps != down || cfg.Options.MaxSendKbps != up {
			t.Fatalf("got %d/%d, want %d/%d", cfg.Options.MaxRecvKbps, cfg.Options.MaxSendKbps, down, up)
		}
	}
	check(4096, 64)
	p.matching = true
	check(768, 64)
	p.settings.Limits.MatchUp = 256
	check(768, 64)
	p.settings.Limits.Up = 0
	check(768, 256)
	p.settings.Limits.Auto = false
	check(4096, 0)
}
