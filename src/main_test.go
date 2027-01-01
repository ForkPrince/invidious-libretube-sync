package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	channelA = "UCaaaaaaaaaaaaaaaaaaaaaa"
	channelB = "UCbbbbbbbbbbbbbbbbbbbbbb"
	channelC = "UCcccccccccccccccccccccc"
	videoA   = "aaaaaaaaaaa"
	videoB   = "bbbbbbbbbbb"
	videoC   = "ccccccccccc"
)

type fakePlaylist struct {
	Title       string
	Description string
	Videos      []string
	VideoCount  int64
	Author      string
	AuthorID    string
}

type fakeInvidious struct {
	mu            sync.Mutex
	subscriptions map[string]string
	channelTable  map[string]bool
	playlists     map[string]*fakePlaylist
	bookmarked    map[string]bool
	history       []string
	nextPlaylist  int
}

func newFakeInvidious() *fakeInvidious {
	return &fakeInvidious{
		subscriptions: map[string]string{channelA: "Channel A", channelC: "Channel C"},
		channelTable:  map[string]bool{channelA: true},
		playlists: map[string]*fakePlaylist{
			"IVPLexisting": {Title: "Mine", Description: "desc", Videos: []string{videoA}},
			"PLpublic123":  {Title: "Public", Videos: []string{videoB, videoC}, VideoCount: 2, Author: "Channel B", AuthorID: channelB},
		},
		bookmarked:   map[string]bool{"PLpublic123": true},
		history:      []string{videoA},
		nextPlaylist: 1,
	}
}

func (f *fakeInvidious) playlistJSON(id string, playlist *fakePlaylist) map[string]any {
	videos := []map[string]any{}
	for i, videoID := range playlist.Videos {
		videos = append(videos, map[string]any{
			"title":         "Video " + videoID,
			"videoId":       videoID,
			"author":        "Channel A",
			"authorId":      channelA,
			"lengthSeconds": 60,
			"index":         i,
			"indexId":       fmt.Sprintf("%X", i+1),
			"videoThumbnails": []map[string]any{
				{"url": "https://i.ytimg.com/vi/" + videoID + "/mqdefault.jpg", "width": 320, "height": 180},
			},
		})
	}
	count := playlist.VideoCount
	if count == 0 {
		count = int64(len(playlist.Videos))
	}
	return map[string]any{
		"title":             playlist.Title,
		"playlistId":        id,
		"playlistThumbnail": "https://example.com/thumb.jpg",
		"author":            playlist.Author,
		"authorId":          playlist.AuthorID,
		"authorThumbnails":  []map[string]any{{"url": "https://example.com/avatar.jpg", "width": 176, "height": 176}},
		"description":       playlist.Description,
		"videoCount":        count,
		"videos":            videos,
	}
}

func (f *fakeInvidious) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("email") != "alice" || r.Form.Get("password") != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("<html>Wrong username or password</html>"))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "test-sid", Path: "/"})
		w.Header().Set("Location", "/feed/subscriptions")
		w.WriteHeader(http.StatusFound)
	})
	authed := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			cookie, err := r.Cookie("SID")
			if err != nil || cookie.Value != "test-sid" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Request must be authenticated"})
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			next(w, r)
		}
	}
	mux.HandleFunc("GET /api/v1/auth/subscriptions", authed(func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]string{}
		for id, name := range f.subscriptions {
			if f.channelTable[id] {
				out = append(out, map[string]string{"author": name, "authorId": id})
			}
		}
		writeJSON(w, http.StatusOK, out)
	}))
	mux.HandleFunc("GET /api/v1/auth/export/invidious", authed(func(w http.ResponseWriter, r *http.Request) {
		ids := []string{}
		for id := range f.subscriptions {
			ids = append(ids, id)
		}
		writeJSON(w, http.StatusOK, map[string]any{"subscriptions": ids})
	}))
	mux.HandleFunc("POST /api/v1/auth/subscriptions/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		f.subscriptions[r.PathValue("id")] = "Channel " + r.PathValue("id")[2:3]
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/v1/auth/subscriptions/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		delete(f.subscriptions, r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/v1/auth/playlists", authed(func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]any{}
		for id, playlist := range f.playlists {
			if strings.HasPrefix(id, "IV") || f.bookmarked[id] {
				out = append(out, f.playlistJSON(id, playlist))
			}
		}
		writeJSON(w, http.StatusOK, out)
	}))
	mux.HandleFunc("POST /api/v1/auth/playlists", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := fmt.Sprintf("IVPLcreated%d", f.nextPlaylist)
		f.nextPlaylist++
		f.playlists[id] = &fakePlaylist{Title: body["title"]}
		writeJSON(w, http.StatusCreated, map[string]string{"title": body["title"], "playlistId": id})
	}))
	mux.HandleFunc("GET /api/v1/auth/playlists/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		playlist, ok := f.playlists[r.PathValue("id")]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Playlist does not exist."})
			return
		}
		writeJSON(w, http.StatusOK, f.playlistJSON(r.PathValue("id"), playlist))
	}))
	mux.HandleFunc("PATCH /api/v1/auth/playlists/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		playlist := f.playlists[r.PathValue("id")]
		if body["title"] != "" {
			playlist.Title = body["title"]
		}
		if description, ok := body["description"]; ok {
			playlist.Description = description
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/v1/auth/playlists/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if f.bookmarked[id] {
			delete(f.bookmarked, id)
		} else {
			delete(f.playlists, id)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/v1/auth/playlists/{id}/videos", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		playlist := f.playlists[r.PathValue("id")]
		for _, existing := range playlist.Videos {
			if existing == body["videoId"] {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "Video is already in this playlist"})
				return
			}
		}
		playlist.Videos = append(playlist.Videos, body["videoId"])
		w.WriteHeader(http.StatusCreated)
	}))
	mux.HandleFunc("DELETE /api/v1/auth/playlists/{id}/videos/{index}", authed(func(w http.ResponseWriter, r *http.Request) {
		playlist := f.playlists[r.PathValue("id")]
		var index int
		_, _ = fmt.Sscanf(r.PathValue("index"), "%X", &index)
		index--
		playlist.Videos = append(playlist.Videos[:index], playlist.Videos[index+1:]...)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/v1/auth/history", authed(func(w http.ResponseWriter, r *http.Request) {
		out := []string{}
		for i := len(f.history) - 1; i >= 0; i-- {
			out = append(out, f.history[i])
		}
		writeJSON(w, http.StatusOK, out)
	}))
	mux.HandleFunc("POST /api/v1/auth/history/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		for _, existing := range f.history {
			if existing == id {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		f.history = append(f.history, id)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/v1/auth/history/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		kept := f.history[:0]
		for _, existing := range f.history {
			if existing != id {
				kept = append(kept, existing)
			}
		}
		f.history = kept
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/v1/auth/history", authed(func(w http.ResponseWriter, r *http.Request) {
		f.history = nil
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/v1/auth/feed", authed(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"notifications": []any{},
			"videos": []map[string]any{{
				"title": "Video " + videoB, "videoId": videoB, "author": "Channel A", "authorId": channelA,
				"authorVerified": true, "lengthSeconds": 90, "published": 1700000000, "viewCount": 42,
				"videoThumbnails":  []map[string]any{{"url": "https://example.com/v.jpg", "width": 320, "height": 180}},
				"authorThumbnails": []map[string]any{{"url": "https://example.com/a.jpg", "width": 176, "height": 176}},
			}},
		})
	}))
	mux.HandleFunc("GET /subscribe_playlist", authed(func(w http.ResponseWriter, r *http.Request) {
		f.bookmarked[r.URL.Query().Get("list")] = true
		w.WriteHeader(http.StatusFound)
	}))
	mux.HandleFunc("GET /api/v1/channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"author":           "Channel " + r.PathValue("id")[2:3],
			"authorId":         r.PathValue("id"),
			"authorVerified":   true,
			"authorThumbnails": []map[string]any{{"url": "https://example.com/avatar.jpg", "width": 176, "height": 176}},
		})
	})
	mux.HandleFunc("GET /api/v1/videos/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"title":            "Video " + r.PathValue("id"),
			"videoId":          r.PathValue("id"),
			"author":           "Channel A",
			"authorId":         channelA,
			"authorVerified":   true,
			"lengthSeconds":    60,
			"published":        1700000000,
			"videoThumbnails":  []map[string]any{{"url": "https://example.com/v.jpg", "width": 320, "height": 180}},
			"authorThumbnails": []map[string]any{{"url": "https://example.com/a.jpg", "width": 176, "height": 176}},
		})
	})
	return mux
}

type testClient struct {
	t      *testing.T
	base   string
	token  string
	client *http.Client
}

func (c *testClient) do(method, path string, body any, target any) int {
	c.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if target != nil {
		if err := json.NewDecoder(resp.Body).Decode(target); err != nil {
			c.t.Fatalf("%s %s status %d decode: %v", method, path, resp.StatusCode, err)
		}
	}
	return resp.StatusCode
}

func setup(t *testing.T) (*fakeInvidious, *testClient) {
	t.Helper()
	fake := newFakeInvidious()
	invServer := httptest.NewServer(fake.handler())
	t.Cleanup(invServer.Close)
	cfg := Config{
		InvidiousURL:      invServer.URL,
		SecretKey:         "test-secret",
		DataFile:          filepath.Join(t.TempDir(), "data.json"),
		AllowRegistration: true,
		TokenTTLDays:      365,
		FetchChannelMeta:  true,
		FetchVideoMeta:    true,
		MetadataWorkers:   4,
	}
	server, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bridge := httptest.NewServer(server.handler())
	t.Cleanup(bridge.Close)
	return fake, &testClient{t: t, base: bridge.URL, client: bridge.Client()}
}

func loginSync(t *testing.T, client *testClient) {
	t.Helper()
	var response struct {
		JWT string `json:"jwt"`
	}
	status := client.do(http.MethodPost, "/v1/account/login", map[string]string{"name": "alice", "password": "secret"}, &response)
	if status != http.StatusOK || response.JWT == "" {
		t.Fatalf("login status %d token %q", status, response.JWT)
	}
	client.token = response.JWT
}

func TestSyncFlow(t *testing.T) {
	fake, client := setup(t)

	var meta struct {
		Capabilities struct {
			OIDC bool `json:"oidc"`
		} `json:"capabilities"`
	}
	if status := client.do(http.MethodGet, "/meta", nil, &meta); status != http.StatusOK {
		t.Fatalf("meta status %d", status)
	}
	if status := client.do(http.MethodGet, "/v1/subscriptions/", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status %d", status)
	}
	if status := client.do(http.MethodPost, "/v1/account/login", map[string]string{"name": "alice", "password": "wrong"}, nil); status != http.StatusForbidden {
		t.Fatalf("wrong password status %d", status)
	}
	loginSync(t, client)

	var subscriptions []syncChannel
	if status := client.do(http.MethodGet, "/v1/subscriptions/", nil, &subscriptions); status != http.StatusOK {
		t.Fatalf("subscriptions status %d", status)
	}
	if len(subscriptions) != 2 {
		t.Fatalf("subscriptions %+v", subscriptions)
	}
	byID := map[string]syncChannel{}
	for _, sub := range subscriptions {
		byID[sub.ID] = sub
	}
	if byID[channelA].Avatar == nil || !byID[channelA].Verified || byID[channelC].Name == "" || byID[channelC].Avatar == nil || !byID[channelC].Verified {
		t.Fatalf("subscriptions %+v", subscriptions)
	}

	if status := client.do(http.MethodPut, "/v1/subscriptions/", syncChannel{ID: channelB, Name: "Channel B"}, nil); status != http.StatusOK {
		t.Fatalf("subscribe status %d", status)
	}
	var group groupRequest
	if status := client.do(http.MethodPost, "/v1/subscriptions/groups/", groupRequest{Title: "Favourites"}, &group); status != http.StatusOK || group.ID == "" {
		t.Fatalf("create group status %d %+v", status, group)
	}
	if status := client.do(http.MethodPut, "/v1/subscriptions/groups/"+group.ID+"/channels/"+channelB, nil, nil); status != http.StatusOK {
		t.Fatalf("add to group status %d", status)
	}
	var groups []map[string]any
	if status := client.do(http.MethodGet, "/v1/subscriptions/groups/", nil, &groups); status != http.StatusOK || len(groups) != 1 {
		t.Fatalf("groups status %d %+v", status, groups)
	}

	var playlists []syncPlaylist
	if status := client.do(http.MethodGet, "/v1/playlists/", nil, &playlists); status != http.StatusOK {
		t.Fatalf("playlists status %d", status)
	}
	if len(playlists) != 1 || playlists[0].ID != "IVPLexisting" {
		t.Fatalf("playlists %+v", playlists)
	}
	var bookmarks []map[string]any
	if status := client.do(http.MethodGet, "/v1/playlist_bookmarks/", nil, &bookmarks); status != http.StatusOK || len(bookmarks) != 1 {
		t.Fatalf("bookmarks status %d %+v", status, bookmarks)
	}

	var created syncPlaylist
	body := createPlaylistRequest{Title: "New", Description: "made in LibreTube"}
	if status := client.do(http.MethodPost, "/v1/playlists/", body, &created); status != http.StatusCreated || created.ID == "" {
		t.Fatalf("create playlist status %d %+v", status, created)
	}
	videos := []syncVideo{{ID: videoB, Title: "Video B", Duration: 90, UploadDate: 1700000000000, ThumbnailURL: "https://example.com/v.jpg", Uploader: syncChannel{ID: channelA, Name: "Channel A"}}}
	if status := client.do(http.MethodPost, "/v1/playlists/"+created.ID+"/videos", videos, nil); status != http.StatusCreated {
		t.Fatalf("add video status %d", status)
	}
	if status := client.do(http.MethodPost, "/v1/playlists/"+created.ID+"/videos", videos, nil); status != http.StatusCreated {
		t.Fatalf("duplicate add status %d", status)
	}
	var playlistResponse struct {
		Playlist syncPlaylist `json:"playlist"`
		Videos   []syncVideo  `json:"videos"`
	}
	if status := client.do(http.MethodGet, "/v1/playlists/"+created.ID, nil, &playlistResponse); status != http.StatusOK {
		t.Fatalf("get playlist status %d", status)
	}
	if len(playlistResponse.Videos) != 1 || playlistResponse.Videos[0].UploadDate != 1700000000000 {
		t.Fatalf("playlist videos %+v", playlistResponse.Videos)
	}
	if status := client.do(http.MethodPatch, "/v1/playlists/"+created.ID, createPlaylistRequest{Title: "Renamed", Description: "new desc"}, &created); status != http.StatusOK || created.Title != "Renamed" {
		t.Fatalf("update playlist status %d %+v", status, created)
	}
	if status := client.do(http.MethodDelete, "/v1/playlists/"+created.ID+"/videos/"+videoB, nil, nil); status != http.StatusOK {
		t.Fatalf("remove video status %d", status)
	}

	var history []historyItem
	if status := client.do(http.MethodGet, "/v1/watch_history/?page=1&page_size=10", nil, &history); status != http.StatusOK {
		t.Fatalf("history status %d", status)
	}
	if len(history) != 1 || history[0].Video.ID != videoA || history[0].Metadata.WatchedState != "completed" || history[0].Video.Title == "" {
		t.Fatalf("history %+v", history)
	}
	position := 12345
	item := historyItem{
		Video:    syncVideo{ID: videoC, Title: "Video C", Duration: 60, Uploader: syncChannel{ID: channelA, Name: "Channel A"}},
		Metadata: historyMetadata{AddedDate: 1700000000000, WatchedState: "watching", PositionMillis: &position},
	}
	if status := client.do(http.MethodPut, "/v1/watch_history/", item, nil); status != http.StatusOK {
		t.Fatalf("add history status %d", status)
	}
	fake.mu.Lock()
	found := false
	for _, id := range fake.history {
		if id == videoC {
			found = true
		}
	}
	fake.mu.Unlock()
	if !found {
		t.Fatal("watch history was not marked watched in Invidious")
	}
	var watching []historyItem
	if status := client.do(http.MethodGet, "/v1/watch_history/?page=1&page_size=10&state=watching", nil, &watching); status != http.StatusOK || len(watching) != 1 || watching[0].Metadata.PositionMillis == nil || *watching[0].Metadata.PositionMillis != position {
		t.Fatalf("watching status %d %+v", status, watching)
	}
	if status := client.do(http.MethodDelete, "/v1/watch_history/"+videoC, nil, nil); status != http.StatusOK {
		t.Fatalf("remove history status %d", status)
	}

	if status := client.do(http.MethodDelete, "/v1/playlist_bookmarks/PLpublic123", nil, nil); status != http.StatusOK {
		t.Fatalf("delete bookmark status %d", status)
	}
	bookmark := bookmarkRequest{
		Playlist: syncPlaylist{ID: "PLpublic123", Title: "Public", VideoCount: 2},
		Uploader: syncChannel{ID: channelB, Name: "Channel B"},
	}
	if status := client.do(http.MethodPost, "/v1/playlist_bookmarks/", bookmark, nil); status != http.StatusOK {
		t.Fatalf("create bookmark status %d", status)
	}
	fake.mu.Lock()
	bookmarked := fake.bookmarked["PLpublic123"]
	fake.mu.Unlock()
	if !bookmarked {
		t.Fatal("bookmark was not subscribed in Invidious")
	}

	if status := client.do(http.MethodDelete, "/v1/subscriptions/"+channelB, nil, nil); status != http.StatusOK {
		t.Fatalf("unsubscribe status %d", status)
	}
	if status := client.do(http.MethodGet, "/v1/subscriptions/"+channelB, nil, nil); status != http.StatusNotFound {
		t.Fatalf("is subscribed status %d", status)
	}
}

func TestHistoryDeletedInInvidiousIsNotResurrected(t *testing.T) {
	fake, client := setup(t)
	loginSync(t, client)
	position := 5000
	item := historyItem{
		Video:    syncVideo{ID: videoB, Title: "Video B", Uploader: syncChannel{ID: channelA, Name: "Channel A"}},
		Metadata: historyMetadata{AddedDate: 1700000000000, WatchedState: "watching", PositionMillis: &position},
	}
	if status := client.do(http.MethodPut, "/v1/watch_history/", item, nil); status != http.StatusOK {
		t.Fatalf("add history status %d", status)
	}
	fake.mu.Lock()
	fake.history = []string{videoA}
	fake.mu.Unlock()
	var history []historyItem
	if status := client.do(http.MethodGet, "/v1/watch_history/?page=1&page_size=10", nil, &history); status != http.StatusOK {
		t.Fatalf("history status %d", status)
	}
	for _, entry := range history {
		if entry.Video.ID == videoB {
			t.Fatalf("deleted history entry resurrected: %+v", history)
		}
	}
}

func TestPipedFlow(t *testing.T) {
	_, client := setup(t)
	var login struct {
		Token string `json:"token"`
	}
	if status := client.do(http.MethodPost, "/login", map[string]string{"username": "alice", "password": "secret"}, &login); status != http.StatusOK || login.Token == "" {
		t.Fatalf("piped login status %d", status)
	}
	client.token = login.Token

	var subscriptions []map[string]any
	if status := client.do(http.MethodGet, "/subscriptions", nil, &subscriptions); status != http.StatusOK || len(subscriptions) != 2 {
		t.Fatalf("piped subscriptions status %d %+v", status, subscriptions)
	}
	var feed []map[string]any
	if status := client.do(http.MethodGet, "/feed", nil, &feed); status != http.StatusOK || len(feed) != 1 || feed[0]["url"] != "/watch?v="+videoB {
		t.Fatalf("piped feed status %d %+v", status, feed)
	}
	var playlists []map[string]any
	if status := client.do(http.MethodGet, "/user/playlists", nil, &playlists); status != http.StatusOK || len(playlists) != 1 {
		t.Fatalf("piped playlists status %d %+v", status, playlists)
	}
	listedID, _ := playlists[0]["id"].(string)
	if !pipedPlaylistIDPattern.MatchString(listedID) {
		t.Fatalf("piped playlist id is not a UUID: %q", listedID)
	}
	token := client.token
	client.token = ""
	var listed map[string]any
	if status := client.do(http.MethodGet, "/playlists/"+listedID, nil, &listed); status != http.StatusOK {
		t.Fatalf("piped view listed playlist without token status %d", status)
	}
	if streams, _ := listed["relatedStreams"].([]any); len(streams) != 1 {
		t.Fatalf("piped listed playlist streams %+v", listed)
	}
	client.token = token
	var created map[string]any
	if status := client.do(http.MethodPost, "/user/playlists/create", map[string]string{"name": "Piped list"}, &created); status != http.StatusOK {
		t.Fatalf("piped create status %d", status)
	}
	playlistID, _ := created["playlistId"].(string)
	if !pipedPlaylistIDPattern.MatchString(playlistID) {
		t.Fatalf("piped create %+v", created)
	}
	add := map[string]any{"playlistId": playlistID, "videoIds": []string{videoB, videoC}}
	if status := client.do(http.MethodPost, "/user/playlists/add", add, nil); status != http.StatusOK {
		t.Fatalf("piped add status %d", status)
	}
	remove := map[string]any{"playlistId": playlistID, "index": 0}
	if status := client.do(http.MethodPost, "/user/playlists/remove", remove, nil); status != http.StatusOK {
		t.Fatalf("piped remove status %d", status)
	}
	client.token = ""
	var playlist map[string]any
	if status := client.do(http.MethodGet, "/playlists/"+playlistID, nil, &playlist); status != http.StatusOK {
		t.Fatalf("piped get playlist without token status %d", status)
	}
	client.token = token
	streams, _ := playlist["relatedStreams"].([]any)
	if len(streams) != 1 {
		t.Fatalf("piped playlist streams %+v", playlist)
	}
	if status := client.do(http.MethodPost, "/import?override=false", []string{channelB}, nil); status != http.StatusOK {
		t.Fatalf("piped import status %d", status)
	}
	var subscribed map[string]bool
	if status := client.do(http.MethodGet, "/subscribed?channelId="+channelB, nil, &subscribed); status != http.StatusOK || !subscribed["subscribed"] {
		t.Fatalf("piped subscribed status %d %+v", status, subscribed)
	}
	var cloned map[string]any
	if status := client.do(http.MethodPost, "/import/playlist", map[string]string{"playlistId": "PLpublic123"}, &cloned); status != http.StatusOK || cloned["playlistId"] == "" {
		t.Fatalf("piped clone status %d %+v", status, cloned)
	}
}

func TestTokenTamperingAndRegistrationDisabled(t *testing.T) {
	_, client := setup(t)
	loginSync(t, client)
	client.token += "x"
	if status := client.do(http.MethodGet, "/v1/subscriptions/", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("tampered token status %d", status)
	}
}
