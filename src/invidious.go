package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

type InvidiousClient struct {
	base string
	http *http.Client
}

type upstreamError struct {
	Status  int
	Message string
}

func (e *upstreamError) Error() string {
	return e.Message
}

func NewInvidiousClient(base string) *InvidiousClient {
	return &InvidiousClient{
		base: strings.TrimRight(base, "/"),
		http: &http.Client{Timeout: 60 * time.Second},
	}
}

var tagPattern = regexp.MustCompile(`<[^>]*>`)

func cleanMessage(raw []byte) string {
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &payload); err == nil && payload.Error != "" {
		return payload.Error
	}
	text := tagPattern.ReplaceAllString(string(raw), " ")
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

func (c *InvidiousClient) Login(username, password string) (string, error) {
	form := url.Values{}
	form.Set("email", strings.ToLower(strings.TrimSpace(username)))
	form.Set("password", password)
	req, err := http.NewRequest(http.MethodPost, c.base+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "invidious-libretube-sync/"+version)
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", &upstreamError{Status: http.StatusBadGateway, Message: "could not reach Invidious: " + err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "SID" && cookie.Value != "" {
			return cookie.Value, nil
		}
	}
	message := cleanMessage(body)
	if resp.StatusCode == http.StatusUnauthorized || strings.Contains(strings.ToLower(message), "wrong username or password") {
		return "", &upstreamError{Status: http.StatusForbidden, Message: "invalid accountname or password"}
	}
	if message == "" {
		message = fmt.Sprintf("Invidious login failed with status %d", resp.StatusCode)
	}
	status := resp.StatusCode
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}
	return "", &upstreamError{Status: status, Message: message}
}

func (c *InvidiousClient) do(sid, method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "invidious-libretube-sync/"+version)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: "SID", Value: sid})
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, &upstreamError{Status: http.StatusBadGateway, Message: "could not reach Invidious: " + err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if resp.StatusCode >= 400 {
		message := cleanMessage(raw)
		if message == "" {
			message = fmt.Sprintf("Invidious returned status %d", resp.StatusCode)
		}
		return resp.StatusCode, raw, &upstreamError{Status: resp.StatusCode, Message: message}
	}
	return resp.StatusCode, raw, nil
}

func (c *InvidiousClient) getJSON(sid, path string, target any) error {
	_, raw, err := c.do(sid, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return &upstreamError{Status: http.StatusBadGateway, Message: "invalid response from Invidious"}
	}
	return nil
}

type thumbnail struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

func pickThumbnail(thumbnails []thumbnail, targetWidth int) string {
	best := ""
	bestDiff := 1 << 30
	for _, thumb := range thumbnails {
		if thumb.URL == "" {
			continue
		}
		diff := thumb.Width - targetWidth
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			bestDiff = diff
			best = thumb.URL
		}
	}
	return best
}

func absolutize(base, value string) string {
	if value == "" || strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "//") {
		return value
	}
	if strings.HasPrefix(value, "/") {
		return base + value
	}
	return value
}

type invSubscription struct {
	Author           string      `json:"author"`
	AuthorID         string      `json:"authorId"`
	AuthorVerified   *bool       `json:"authorVerified"`
	AuthorThumbnails []thumbnail `json:"authorThumbnails"`
}

type invPlaylistVideo struct {
	Title         string      `json:"title"`
	VideoID       string      `json:"videoId"`
	Author        string      `json:"author"`
	AuthorID      string      `json:"authorId"`
	LengthSeconds int         `json:"lengthSeconds"`
	Published     int64       `json:"published"`
	Index         int         `json:"index"`
	IndexID       string      `json:"indexId"`
	LiveNow       bool        `json:"liveNow"`
	Thumbnails    []thumbnail `json:"videoThumbnails"`
}

type invPlaylist struct {
	Title             string             `json:"title"`
	PlaylistID        string             `json:"playlistId"`
	PlaylistThumbnail string             `json:"playlistThumbnail"`
	Author            string             `json:"author"`
	AuthorID          string             `json:"authorId"`
	AuthorThumbnails  []thumbnail        `json:"authorThumbnails"`
	Description       string             `json:"description"`
	VideoCount        int64              `json:"videoCount"`
	IsListed          bool               `json:"isListed"`
	Videos            []invPlaylistVideo `json:"videos"`
}

type invFeedVideo struct {
	Title            string      `json:"title"`
	VideoID          string      `json:"videoId"`
	Author           string      `json:"author"`
	AuthorID         string      `json:"authorId"`
	AuthorVerified   bool        `json:"authorVerified"`
	AuthorThumbnails []thumbnail `json:"authorThumbnails"`
	Thumbnails       []thumbnail `json:"videoThumbnails"`
	Description      string      `json:"description"`
	ViewCount        int64       `json:"viewCount"`
	Published        int64       `json:"published"`
	LengthSeconds    int         `json:"lengthSeconds"`
	LiveNow          bool        `json:"liveNow"`
	IsShort          bool        `json:"isShort"`
}

func (c *InvidiousClient) Subscriptions(sid string) ([]invSubscription, error) {
	var known []invSubscription
	if err := c.getJSON(sid, "/api/v1/auth/subscriptions", &known); err != nil {
		return nil, err
	}
	var exported struct {
		Subscriptions []string `json:"subscriptions"`
	}
	if err := c.getJSON(sid, "/api/v1/auth/export/invidious", &exported); err != nil || len(exported.Subscriptions) == 0 {
		if known == nil {
			known = []invSubscription{}
		}
		return known, nil
	}
	byID := map[string]invSubscription{}
	for _, sub := range known {
		byID[sub.AuthorID] = sub
	}
	subscriptions := make([]invSubscription, 0, len(exported.Subscriptions))
	seen := map[string]bool{}
	for _, id := range exported.Subscriptions {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if sub, ok := byID[id]; ok {
			subscriptions = append(subscriptions, sub)
		} else {
			subscriptions = append(subscriptions, invSubscription{AuthorID: id})
		}
	}
	return subscriptions, nil
}

func (c *InvidiousClient) Playlists(sid string) ([]invPlaylist, error) {
	var playlists []invPlaylist
	err := c.getJSON(sid, "/api/v1/auth/playlists", &playlists)
	if playlists == nil {
		playlists = []invPlaylist{}
	}
	return playlists, err
}

func (c *InvidiousClient) Playlist(sid, playlistID string) (invPlaylist, error) {
	var playlist invPlaylist
	err := c.getJSON(sid, "/api/v1/auth/playlists/"+url.PathEscape(playlistID), &playlist)
	if err != nil {
		return playlist, err
	}
	for len(playlist.Videos) < int(playlist.VideoCount) {
		page := len(playlist.Videos)/200 + 1
		var next invPlaylist
		path := fmt.Sprintf("/api/v1/auth/playlists/%s?page=%d", url.PathEscape(playlistID), page)
		if err := c.getJSON(sid, path, &next); err != nil {
			return playlist, err
		}
		if len(next.Videos) == 0 {
			break
		}
		playlist.Videos = append(playlist.Videos, next.Videos...)
	}
	if playlist.Videos == nil {
		playlist.Videos = []invPlaylistVideo{}
	}
	return playlist, nil
}

func (c *InvidiousClient) History(sid string) ([]string, error) {
	var all []string
	for page := 1; ; page++ {
		var ids []string
		path := fmt.Sprintf("/api/v1/auth/history?page=%d&max_results=1500", page)
		if err := c.getJSON(sid, path, &ids); err != nil {
			return nil, err
		}
		all = append(all, ids...)
		if len(ids) < 1500 {
			break
		}
	}
	if all == nil {
		all = []string{}
	}
	return all, nil
}

func (c *InvidiousClient) ChannelMeta(channelID string) (ChannelMeta, error) {
	var channel struct {
		Author           string      `json:"author"`
		AuthorID         string      `json:"authorId"`
		AuthorVerified   bool        `json:"authorVerified"`
		AuthorThumbnails []thumbnail `json:"authorThumbnails"`
	}
	err := c.getJSON("", "/api/v1/channels/"+url.PathEscape(channelID), &channel)
	if err != nil {
		return ChannelMeta{}, err
	}
	return ChannelMeta{
		ID:       channelID,
		Name:     channel.Author,
		Avatar:   absolutize(c.base, pickThumbnail(channel.AuthorThumbnails, 176)),
		Verified: channel.AuthorVerified,
	}, nil
}

func (c *InvidiousClient) VideoMeta(videoID string) (VideoMeta, error) {
	var video struct {
		Title            string      `json:"title"`
		VideoID          string      `json:"videoId"`
		Author           string      `json:"author"`
		AuthorID         string      `json:"authorId"`
		AuthorVerified   bool        `json:"authorVerified"`
		AuthorThumbnails []thumbnail `json:"authorThumbnails"`
		Thumbnails       []thumbnail `json:"videoThumbnails"`
		LengthSeconds    int         `json:"lengthSeconds"`
		Published        int64       `json:"published"`
	}
	err := c.getJSON("", "/api/v1/videos/"+url.PathEscape(videoID), &video)
	if err != nil {
		return VideoMeta{}, err
	}
	thumb := absolutize(c.base, pickThumbnail(video.Thumbnails, 320))
	if thumb == "" {
		thumb = "https://i.ytimg.com/vi/" + videoID + "/mqdefault.jpg"
	}
	return VideoMeta{
		ID:           videoID,
		Title:        video.Title,
		Duration:     video.LengthSeconds,
		UploadDate:   video.Published * 1000,
		ThumbnailURL: thumb,
		Uploader: ChannelMeta{
			ID:       video.AuthorID,
			Name:     video.Author,
			Avatar:   absolutize(c.base, pickThumbnail(video.AuthorThumbnails, 176)),
			Verified: video.AuthorVerified,
		},
	}, nil
}

func parallelMap[T any](workers int, items []string, fn func(string) T) []T {
	results := make([]T, len(items))
	semaphore := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i, item := range items {
		wg.Add(1)
		go func(index int, value string) {
			defer wg.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			results[index] = fn(value)
		}(i, item)
	}
	wg.Wait()
	return results
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	if upstream, ok := err.(*upstreamError); ok {
		status := upstream.Status
		message := upstream.Message
		if status == http.StatusForbidden && strings.Contains(message, "authenticated") {
			status = http.StatusUnauthorized
			message = "Invidious session expired or was revoked, please log in again"
		}
		writeError(w, r, status, message)
		return
	}
	writeError(w, r, http.StatusInternalServerError, err.Error())
}

var (
	videoIDPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	channelIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{10,64}$`)
	playlistIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{5,128}$`)
)

func isOwnPlaylist(playlistID string) bool {
	return strings.HasPrefix(playlistID, "IV")
}
