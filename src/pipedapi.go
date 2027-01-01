package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var pipedPlaylistIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (s *Server) pipedLogin(w http.ResponseWriter, r *http.Request) {
	if token, ok := s.login(w, r, false); ok {
		writeJSON(w, http.StatusOK, map[string]string{"token": token})
	}
}

func (s *Server) pipedRegister(w http.ResponseWriter, r *http.Request) {
	if token, ok := s.login(w, r, true); ok {
		writeJSON(w, http.StatusOK, map[string]string{"token": token})
	}
}

func (s *Server) pipedDeleteAccount(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusForbidden, "this account is your Invidious account, delete it in Invidious if you really want to")
}

func pipedOK(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]string{"message": "ok"})
}

func streamItem(video syncVideo, views int64, isShort bool) map[string]any {
	return map[string]any{
		"url":              "/watch?v=" + video.ID,
		"type":             "stream",
		"title":            video.Title,
		"thumbnail":        video.ThumbnailURL,
		"uploaderName":     video.Uploader.Name,
		"uploaderUrl":      "/channel/" + video.Uploader.ID,
		"uploaderAvatar":   video.Uploader.Avatar,
		"uploadedDate":     nil,
		"duration":         video.Duration,
		"views":            views,
		"uploaderVerified": video.Uploader.Verified,
		"uploaded":         video.UploadDate,
		"shortDescription": nil,
		"isShort":          isShort,
	}
}

func (s *Server) pipedFeed(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	maxResults := 100
	if value, err := strconv.Atoi(r.URL.Query().Get("max_results")); err == nil && value > 0 {
		maxResults = value
	}
	var feed struct {
		Videos []invFeedVideo `json:"videos"`
	}
	path := "/api/v1/auth/feed?max_results=" + strconv.Itoa(maxResults)
	if err := s.inv.getJSON(sess.SID, path, &feed); err != nil {
		fail(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(feed.Videos))
	for _, video := range feed.Videos {
		thumb := absolutize(s.inv.base, pickThumbnail(video.Thumbnails, 320))
		if thumb == "" {
			thumb = "https://i.ytimg.com/vi/" + video.VideoID + "/mqdefault.jpg"
		}
		out = append(out, streamItem(syncVideo{
			ID:           video.VideoID,
			Title:        video.Title,
			Duration:     video.LengthSeconds,
			UploadDate:   video.Published * 1000,
			ThumbnailURL: thumb,
			Uploader: syncChannel{
				ID:       video.AuthorID,
				Name:     video.Author,
				Avatar:   stringPtr(absolutize(s.inv.base, pickThumbnail(video.AuthorThumbnails, 176))),
				Verified: video.AuthorVerified,
			},
		}, video.ViewCount, video.IsShort))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) pipedSubscriptions(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	subscriptions, err := s.inv.Subscriptions(sess.SID)
	if err != nil {
		fail(w, r, err)
		return
	}
	channels := s.resolveChannels(subscriptions)
	out := make([]map[string]any, 0, len(channels))
	for _, channel := range channels {
		out = append(out, map[string]any{
			"url":      "/channel/" + channel.ID,
			"name":     channel.Name,
			"avatar":   channel.Avatar,
			"verified": channel.Verified,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) pipedSubscribed(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	channelID := r.URL.Query().Get("channelId")
	subscriptions, err := s.inv.Subscriptions(sess.SID)
	if err != nil {
		fail(w, r, err)
		return
	}
	subscribed := false
	for _, sub := range subscriptions {
		if sub.AuthorID == channelID {
			subscribed = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"subscribed": subscribed})
}

type subscribeRequest struct {
	ChannelID string `json:"channelId"`
}

func (s *Server) pipedSubscribe(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req subscribeRequest
	if err := decodeJSON(r, &req); err != nil || !channelIDPattern.MatchString(req.ChannelID) {
		writeError(w, r, http.StatusBadRequest, "invalid channel id")
		return
	}
	if _, _, err := s.inv.do(sess.SID, http.MethodPost, "/api/v1/auth/subscriptions/"+url.PathEscape(req.ChannelID), nil); err != nil {
		fail(w, r, err)
		return
	}
	pipedOK(w)
}

func (s *Server) pipedUnsubscribe(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req subscribeRequest
	if err := decodeJSON(r, &req); err != nil || !channelIDPattern.MatchString(req.ChannelID) {
		writeError(w, r, http.StatusBadRequest, "invalid channel id")
		return
	}
	if _, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/subscriptions/"+url.PathEscape(req.ChannelID), nil); err != nil {
		fail(w, r, err)
		return
	}
	pipedOK(w)
}

func (s *Server) pipedImportSubscriptions(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var channelIDs []string
	if err := decodeJSON(r, &channelIDs); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	override := r.URL.Query().Get("override") == "true"
	current, err := s.inv.Subscriptions(sess.SID)
	if err != nil {
		fail(w, r, err)
		return
	}
	currentSet := map[string]bool{}
	for _, sub := range current {
		currentSet[sub.AuthorID] = true
	}
	wantedSet := map[string]bool{}
	var toAdd []string
	for _, channelID := range channelIDs {
		channelID = strings.TrimSpace(channelID)
		if !channelIDPattern.MatchString(channelID) {
			continue
		}
		wantedSet[channelID] = true
		if !currentSet[channelID] {
			toAdd = append(toAdd, channelID)
		}
	}
	results := parallelMap(s.cfg.MetadataWorkers, toAdd, func(channelID string) error {
		_, _, err := s.inv.do(sess.SID, http.MethodPost, "/api/v1/auth/subscriptions/"+url.PathEscape(channelID), nil)
		return err
	})
	for _, err := range results {
		if err != nil {
			fail(w, r, err)
			return
		}
	}
	if override {
		var toRemove []string
		for channelID := range currentSet {
			if !wantedSet[channelID] {
				toRemove = append(toRemove, channelID)
			}
		}
		results := parallelMap(s.cfg.MetadataWorkers, toRemove, func(channelID string) error {
			_, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/subscriptions/"+url.PathEscape(channelID), nil)
			return err
		})
		for _, err := range results {
			if err != nil {
				fail(w, r, err)
				return
			}
		}
	}
	pipedOK(w)
}

type editPlaylistRequest struct {
	PlaylistID  string   `json:"playlistId"`
	VideoID     string   `json:"videoId"`
	VideoIDs    []string `json:"videoIds"`
	NewName     string   `json:"newName"`
	Description *string  `json:"description"`
	Index       *int     `json:"index"`
	Name        string   `json:"name"`
}

func (s *Server) pipedPlaylistID(sess session, playlistID string) string {
	mac := hmac.New(sha256.New, []byte(s.cfg.SecretKey))
	mac.Write([]byte("piped-playlist:"))
	mac.Write([]byte(sess.UserKey))
	mac.Write([]byte{0})
	mac.Write([]byte(playlistID))
	sum := mac.Sum(nil)
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", encoded[0:8], encoded[8:12], encoded[12:16], encoded[16:20], encoded[20:32])
}

func (s *Server) resolvePipedPlaylistID(sess session, id string) string {
	if pipedPlaylistIDPattern.MatchString(id) {
		if snapshot, ok := s.store.PipedPlaylist(strings.ToLower(id)); ok && snapshot.Owner == sess.UserKey {
			return snapshot.PlaylistID
		}
	}
	return id
}

func (s *Server) cachePipedPlaylist(sess session, playlist invPlaylist) string {
	id := s.pipedPlaylistID(sess, playlist.PlaylistID)
	uploader := ""
	uploaderURL := ""
	if playlist.AuthorID != "" {
		uploader = playlist.Author
		uploaderURL = "/channel/" + playlist.AuthorID
	}
	s.store.PutPipedPlaylist(id, PipedPlaylistSnapshot{
		Owner:          sess.UserKey,
		PlaylistID:     playlist.PlaylistID,
		Name:           playlist.Title,
		Description:    playlist.Description,
		ThumbnailURL:   s.playlistThumbnail(sess.UserKey, playlist),
		Uploader:       uploader,
		UploaderURL:    uploaderURL,
		UploaderAvatar: absolutize(s.inv.base, pickThumbnail(playlist.AuthorThumbnails, 176)),
		VideoCount:     playlist.VideoCount,
		Videos:         s.playlistVideosToSync(playlist),
		Updated:        time.Now().Unix(),
	})
	return id
}

func (s *Server) refreshPipedPlaylist(sess session, playlistID string) string {
	if playlist, err := s.inv.Playlist(sess.SID, playlistID); err == nil {
		return s.cachePipedPlaylist(sess, playlist)
	}
	return s.pipedPlaylistID(sess, playlistID)
}

func pipedPlaylistResponse(name, description, thumbnail, uploader, uploaderURL, uploaderAvatar string, videoCount int64, videos []syncVideo) map[string]any {
	streams := make([]map[string]any, 0, len(videos))
	for _, video := range videos {
		streams = append(streams, streamItem(video, -1, false))
	}
	return map[string]any{
		"name":           name,
		"description":    description,
		"thumbnailUrl":   stringPtr(thumbnail),
		"bannerUrl":      nil,
		"nextpage":       nil,
		"uploader":       uploader,
		"uploaderUrl":    stringPtr(uploaderURL),
		"uploaderAvatar": stringPtr(uploaderAvatar),
		"videos":         videoCount,
		"relatedStreams": streams,
	}
}

func (s *Server) pipedGetPlaylists(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	own, _, err := s.ownPlaylists(sess)
	if err != nil {
		fail(w, r, err)
		return
	}
	ids := make([]string, len(own))
	byID := map[string]invPlaylist{}
	for i, playlist := range own {
		ids[i] = playlist.PlaylistID
		byID[playlist.PlaylistID] = playlist
	}
	full := parallelMap(s.cfg.MetadataWorkers, ids, func(id string) invPlaylist {
		if fetched, err := s.inv.Playlist(sess.SID, id); err == nil {
			return fetched
		}
		return byID[id]
	})
	out := make([]map[string]any, 0, len(full))
	for _, playlist := range full {
		sync := s.playlistToSync(sess.UserKey, playlist)
		out = append(out, map[string]any{
			"id":               s.cachePipedPlaylist(sess, playlist),
			"name":             sync.Title,
			"shortDescription": sync.Description,
			"thumbnail":        sync.ThumbnailURL,
			"videos":           sync.VideoCount,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) pipedGetPlaylist(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("playlist_id")
	token := r.Header.Get("Authorization")
	if token == "" {
		if cookie, err := r.Cookie("Authorization"); err == nil {
			token = cookie.Value
		}
	}
	if token == "" {
		token = r.URL.Query().Get("authToken")
	}
	if token != "" {
		if sess, err := s.auth.verify(token); err == nil {
			playlist, err := s.inv.Playlist(sess.SID, s.resolvePipedPlaylistID(sess, id))
			if err != nil {
				fail(w, r, err)
				return
			}
			s.cachePipedPlaylist(sess, playlist)
			uploader := ""
			uploaderURL := ""
			if playlist.AuthorID != "" {
				uploader = playlist.Author
				uploaderURL = "/channel/" + playlist.AuthorID
			}
			writeJSON(w, http.StatusOK, pipedPlaylistResponse(
				playlist.Title, playlist.Description, s.playlistThumbnail(sess.UserKey, playlist),
				uploader, uploaderURL, absolutize(s.inv.base, pickThumbnail(playlist.AuthorThumbnails, 176)),
				playlist.VideoCount, s.playlistVideosToSync(playlist),
			))
			return
		}
	}
	if snapshot, ok := s.store.PipedPlaylist(strings.ToLower(id)); ok {
		writeJSON(w, http.StatusOK, pipedPlaylistResponse(
			snapshot.Name, snapshot.Description, snapshot.ThumbnailURL,
			snapshot.Uploader, snapshot.UploaderURL, snapshot.UploaderAvatar,
			snapshot.VideoCount, snapshot.Videos,
		))
		return
	}
	playlist, err := s.inv.Playlist("", id)
	if err != nil {
		fail(w, r, err)
		return
	}
	uploader := ""
	uploaderURL := ""
	if playlist.AuthorID != "" {
		uploader = playlist.Author
		uploaderURL = "/channel/" + playlist.AuthorID
	}
	writeJSON(w, http.StatusOK, pipedPlaylistResponse(
		playlist.Title, playlist.Description, absolutize(s.inv.base, playlist.PlaylistThumbnail),
		uploader, uploaderURL, absolutize(s.inv.base, pickThumbnail(playlist.AuthorThumbnails, 176)),
		playlist.VideoCount, s.playlistVideosToSync(playlist),
	))
}

func (s *Server) pipedCreatePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeError(w, r, http.StatusBadRequest, "playlist name is required")
		return
	}
	playlist, err := s.createPlaylist(sess, req.Name, "", "")
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"playlistId": s.refreshPipedPlaylist(sess, playlist.PlaylistID)})
}

func (s *Server) pipedRenamePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" || req.NewName == "" {
		writeError(w, r, http.StatusBadRequest, "playlistId and newName are required")
		return
	}
	playlistID := s.resolvePipedPlaylistID(sess, req.PlaylistID)
	if _, _, err := s.inv.do(sess.SID, http.MethodPatch, "/api/v1/auth/playlists/"+url.PathEscape(playlistID), map[string]string{"title": req.NewName}); err != nil {
		fail(w, r, err)
		return
	}
	s.refreshPipedPlaylist(sess, playlistID)
	pipedOK(w)
}

func (s *Server) pipedPlaylistDescription(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" || req.Description == nil {
		writeError(w, r, http.StatusBadRequest, "playlistId and description are required")
		return
	}
	playlistID := s.resolvePipedPlaylistID(sess, req.PlaylistID)
	if _, _, err := s.inv.do(sess.SID, http.MethodPatch, "/api/v1/auth/playlists/"+url.PathEscape(playlistID), map[string]string{"description": *req.Description}); err != nil {
		fail(w, r, err)
		return
	}
	s.refreshPipedPlaylist(sess, playlistID)
	pipedOK(w)
}

func (s *Server) pipedDeletePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" {
		writeError(w, r, http.StatusBadRequest, "playlistId is required")
		return
	}
	playlistID := s.resolvePipedPlaylistID(sess, req.PlaylistID)
	if _, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/playlists/"+url.PathEscape(playlistID), nil); err != nil {
		fail(w, r, err)
		return
	}
	s.store.DeletePipedPlaylist(s.pipedPlaylistID(sess, playlistID))
	pipedOK(w)
}

func (s *Server) pipedAddToPlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" {
		writeError(w, r, http.StatusBadRequest, "playlistId is required")
		return
	}
	ids := req.VideoIDs
	if req.VideoID != "" {
		ids = append(ids, req.VideoID)
	}
	videos := make([]syncVideo, len(ids))
	for i, id := range ids {
		videos[i] = syncVideo{ID: id}
	}
	playlistID := s.resolvePipedPlaylistID(sess, req.PlaylistID)
	if err := s.addVideosToPlaylist(sess, playlistID, videos); err != nil {
		fail(w, r, err)
		return
	}
	s.refreshPipedPlaylist(sess, playlistID)
	pipedOK(w)
}

func (s *Server) pipedRemoveFromPlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" {
		writeError(w, r, http.StatusBadRequest, "playlistId is required")
		return
	}
	index := -1
	if req.Index != nil {
		index = *req.Index
	}
	playlistID := s.resolvePipedPlaylistID(sess, req.PlaylistID)
	if err := s.removeVideoFromPlaylist(sess, playlistID, req.VideoID, index); err != nil {
		fail(w, r, err)
		return
	}
	s.refreshPipedPlaylist(sess, playlistID)
	pipedOK(w)
}

func (s *Server) pipedClonePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" {
		writeError(w, r, http.StatusBadRequest, "playlistId is required")
		return
	}
	source, err := s.inv.Playlist(sess.SID, s.resolvePipedPlaylistID(sess, req.PlaylistID))
	if err != nil {
		fail(w, r, err)
		return
	}
	created, err := s.createPlaylist(sess, source.Title, source.Description, "")
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := s.addVideosToPlaylist(sess, created.PlaylistID, s.playlistVideosToSync(source)); err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"playlistId": s.refreshPipedPlaylist(sess, created.PlaylistID)})
}
