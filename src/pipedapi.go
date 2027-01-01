package main

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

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

func (s *Server) pipedGetPlaylists(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	own, _, err := s.ownPlaylists(sess)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(own))
	for _, playlist := range own {
		sync := s.playlistToSync(sess.UserKey, playlist)
		out = append(out, map[string]any{
			"id":               sync.ID,
			"name":             sync.Title,
			"shortDescription": sync.Description,
			"thumbnail":        sync.ThumbnailURL,
			"videos":           sync.VideoCount,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) pipedGetPlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	playlist, err := s.inv.Playlist(sess.SID, r.PathValue("playlist_id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	videos := s.playlistVideosToSync(playlist)
	streams := make([]map[string]any, 0, len(videos))
	for _, video := range videos {
		streams = append(streams, streamItem(video, -1, false))
	}
	var uploaderURL *string
	uploader := ""
	if playlist.AuthorID != "" {
		value := "/channel/" + playlist.AuthorID
		uploaderURL = &value
		uploader = playlist.Author
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":           playlist.Title,
		"description":    playlist.Description,
		"thumbnailUrl":   stringPtr(s.playlistThumbnail(sess.UserKey, playlist)),
		"bannerUrl":      nil,
		"nextpage":       nil,
		"uploader":       uploader,
		"uploaderUrl":    uploaderURL,
		"uploaderAvatar": stringPtr(absolutize(s.inv.base, pickThumbnail(playlist.AuthorThumbnails, 176))),
		"videos":         playlist.VideoCount,
		"relatedStreams": streams,
	})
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
	writeJSON(w, http.StatusOK, map[string]any{"playlistId": playlist.PlaylistID})
}

func (s *Server) pipedRenamePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" || req.NewName == "" {
		writeError(w, r, http.StatusBadRequest, "playlistId and newName are required")
		return
	}
	if _, _, err := s.inv.do(sess.SID, http.MethodPatch, "/api/v1/auth/playlists/"+url.PathEscape(req.PlaylistID), map[string]string{"title": req.NewName}); err != nil {
		fail(w, r, err)
		return
	}
	pipedOK(w)
}

func (s *Server) pipedPlaylistDescription(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" || req.Description == nil {
		writeError(w, r, http.StatusBadRequest, "playlistId and description are required")
		return
	}
	if _, _, err := s.inv.do(sess.SID, http.MethodPatch, "/api/v1/auth/playlists/"+url.PathEscape(req.PlaylistID), map[string]string{"description": *req.Description}); err != nil {
		fail(w, r, err)
		return
	}
	pipedOK(w)
}

func (s *Server) pipedDeletePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" {
		writeError(w, r, http.StatusBadRequest, "playlistId is required")
		return
	}
	if _, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/playlists/"+url.PathEscape(req.PlaylistID), nil); err != nil {
		fail(w, r, err)
		return
	}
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
	if err := s.addVideosToPlaylist(sess, req.PlaylistID, videos); err != nil {
		fail(w, r, err)
		return
	}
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
	if err := s.removeVideoFromPlaylist(sess, req.PlaylistID, req.VideoID, index); err != nil {
		fail(w, r, err)
		return
	}
	pipedOK(w)
}

func (s *Server) pipedClonePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req editPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || req.PlaylistID == "" {
		writeError(w, r, http.StatusBadRequest, "playlistId is required")
		return
	}
	source, err := s.inv.Playlist(sess.SID, req.PlaylistID)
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
	writeJSON(w, http.StatusOK, map[string]any{"playlistId": created.PlaylistID})
}