package main

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type loginRequest struct {
	Name     string `json:"name"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, register bool) (string, bool) {
	var req loginRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid request body")
		return "", false
	}
	username := req.Name
	if username == "" {
		username = req.Username
	}
	if strings.TrimSpace(username) == "" || req.Password == "" {
		writeError(w, r, http.StatusBadRequest, "username and password are required")
		return "", false
	}
	if register && !s.cfg.AllowRegistration {
		writeError(w, r, http.StatusMethodNotAllowed, "registration is disabled on this server, log in with your Invidious account")
		return "", false
	}
	sid, err := s.inv.Login(username, req.Password)
	if err != nil {
		fail(w, r, err)
		return "", false
	}
	token, err := s.auth.issue(username, sid)
	if err != nil {
		fail(w, r, err)
		return "", false
	}
	return token, true
}

func (s *Server) syncLogin(w http.ResponseWriter, r *http.Request) {
	if token, ok := s.login(w, r, false); ok {
		writeJSON(w, http.StatusOK, map[string]string{"jwt": token})
	}
}

func (s *Server) syncRegister(w http.ResponseWriter, r *http.Request) {
	if token, ok := s.login(w, r, true); ok {
		writeJSON(w, http.StatusCreated, map[string]string{"jwt": token})
	}
}

func (s *Server) syncDeleteAccount(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusForbidden, "this account is your Invidious account, delete it in Invidious if you really want to")
}

func (s *Server) syncChangePassword(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusForbidden, "change your password in Invidious")
}

func (s *Server) syncGetSubscriptions(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	subscriptions, err := s.inv.Subscriptions(sess.SID)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.resolveChannels(subscriptions))
}

func (s *Server) syncGetSubscription(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	channelID := r.PathValue("channel_id")
	subscriptions, err := s.inv.Subscriptions(sess.SID)
	if err != nil {
		fail(w, r, err)
		return
	}
	for _, sub := range subscriptions {
		if sub.AuthorID == channelID {
			writeJSON(w, http.StatusOK, s.resolveChannels([]invSubscription{sub})[0])
			return
		}
	}
	writeError(w, r, http.StatusNotFound, "not subscribed to this channel")
}

func (s *Server) syncSubscribe(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var channel syncChannel
	if err := decodeJSON(r, &channel); err != nil || !channelIDPattern.MatchString(channel.ID) {
		writeError(w, r, http.StatusBadRequest, "invalid channel")
		return
	}
	if channel.Name != "" || channel.Avatar != nil {
		s.store.PutChannel(ChannelMeta{ID: channel.ID, Name: channel.Name, Avatar: deref(channel.Avatar), Verified: channel.Verified})
	}
	_, _, err := s.inv.do(sess.SID, http.MethodPost, "/api/v1/auth/subscriptions/"+url.PathEscape(channel.ID), nil)
	if err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) syncUnsubscribe(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	channelID := r.PathValue("channel_id")
	_, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/subscriptions/"+url.PathEscape(channelID), nil)
	if err != nil {
		fail(w, r, err)
		return
	}
	_ = s.store.Update(func(data *storeData) error {
		user := s.store.userLocked(sess.UserKey)
		for i := range user.Groups {
			user.Groups[i].Channels = removeString(user.Groups[i].Channels, channelID)
		}
		return nil
	})
	w.WriteHeader(http.StatusOK)
}

func removeString(values []string, target string) []string {
	out := values[:0]
	for _, value := range values {
		if value != target {
			out = append(out, value)
		}
	}
	return out
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func newID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

type groupRequest struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func (s *Server) groupToSync(group Group) map[string]any {
	channels := make([]syncChannel, 0, len(group.Channels))
	for _, channelID := range group.Channels {
		channels = append(channels, s.resolveChannel(channelID, ""))
	}
	return map[string]any{
		"group":    map[string]string{"id": group.ID, "title": group.Title},
		"channels": channels,
	}
}

func (s *Server) syncGetGroups(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	groups := s.store.User(sess.UserKey).Groups
	out := make([]map[string]any, 0, len(groups))
	for _, group := range groups {
		out = append(out, s.groupToSync(group))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) syncCreateGroup(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req groupRequest
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Title) == "" {
		writeError(w, r, http.StatusBadRequest, "group title is required")
		return
	}
	group := Group{ID: newID(), Title: req.Title, Channels: []string{}}
	err := s.store.Update(func(data *storeData) error {
		user := s.store.userLocked(sess.UserKey)
		user.Groups = append(user.Groups, group)
		return nil
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": group.ID, "title": group.Title})
}

func (s *Server) findGroup(userKey, groupID string) (Group, bool) {
	for _, group := range s.store.User(userKey).Groups {
		if group.ID == groupID {
			return group, true
		}
	}
	return Group{}, false
}

func (s *Server) syncGetGroup(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	group, ok := s.findGroup(sess.UserKey, r.PathValue("group_id"))
	if !ok {
		writeError(w, r, http.StatusNotFound, "subscription group doesn't exist or doesn't belong to this account")
		return
	}
	writeJSON(w, http.StatusOK, s.groupToSync(group))
}

func (s *Server) syncUpdateGroup(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req groupRequest
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Title) == "" {
		writeError(w, r, http.StatusBadRequest, "group title is required")
		return
	}
	groupID := r.PathValue("group_id")
	found := false
	err := s.store.Update(func(data *storeData) error {
		user := s.store.userLocked(sess.UserKey)
		for i := range user.Groups {
			if user.Groups[i].ID == groupID {
				user.Groups[i].Title = req.Title
				found = true
			}
		}
		return nil
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	if !found {
		writeError(w, r, http.StatusNotFound, "subscription group doesn't exist or doesn't belong to this account")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": groupID, "title": req.Title})
}

func (s *Server) syncDeleteGroup(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	groupID := r.PathValue("group_id")
	found := false
	err := s.store.Update(func(data *storeData) error {
		user := s.store.userLocked(sess.UserKey)
		kept := user.Groups[:0]
		for _, group := range user.Groups {
			if group.ID == groupID {
				found = true
				continue
			}
			kept = append(kept, group)
		}
		user.Groups = kept
		return nil
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	if !found {
		writeError(w, r, http.StatusNotFound, "subscription group doesn't exist or doesn't belong to this account")
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) syncAddToGroup(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	groupID := r.PathValue("group_id")
	channelID := r.PathValue("channel_id")
	if _, ok := s.findGroup(sess.UserKey, groupID); !ok {
		writeError(w, r, http.StatusNotFound, "subscription group doesn't exist or doesn't belong to this account")
		return
	}
	subscriptions, err := s.inv.Subscriptions(sess.SID)
	if err != nil {
		fail(w, r, err)
		return
	}
	subscribed := false
	for _, sub := range subscriptions {
		if sub.AuthorID == channelID {
			subscribed = true
			if _, ok := s.store.Channel(sub.AuthorID); !ok {
				s.store.PutChannel(ChannelMeta{ID: sub.AuthorID, Name: sub.Author})
			}
		}
	}
	if !subscribed {
		writeError(w, r, http.StatusBadRequest, "channel has to be subscribed to before it can be added to a channel group")
		return
	}
	err = s.store.Update(func(data *storeData) error {
		user := s.store.userLocked(sess.UserKey)
		for i := range user.Groups {
			if user.Groups[i].ID == groupID && !containsString(user.Groups[i].Channels, channelID) {
				user.Groups[i].Channels = append(user.Groups[i].Channels, channelID)
			}
		}
		return nil
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) syncRemoveFromGroup(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	groupID := r.PathValue("group_id")
	channelID := r.PathValue("channel_id")
	found := false
	err := s.store.Update(func(data *storeData) error {
		user := s.store.userLocked(sess.UserKey)
		for i := range user.Groups {
			if user.Groups[i].ID == groupID {
				found = true
				user.Groups[i].Channels = removeString(user.Groups[i].Channels, channelID)
			}
		}
		return nil
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	if !found {
		writeError(w, r, http.StatusNotFound, "subscription group doesn't exist or doesn't belong to this account")
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) syncGetPlaylists(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	own, _, err := s.ownPlaylists(sess)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := make([]syncPlaylist, 0, len(own))
	for _, playlist := range own {
		out = append(out, s.playlistToSync(sess.UserKey, playlist))
	}
	writeJSON(w, http.StatusOK, out)
}

type createPlaylistRequest struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	Description  string  `json:"description"`
	ThumbnailURL *string `json:"thumbnail_url"`
}

func (s *Server) syncCreatePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req createPlaylistRequest
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Title) == "" {
		writeError(w, r, http.StatusBadRequest, "playlist title is required")
		return
	}
	playlist, err := s.createPlaylist(sess, req.Title, req.Description, deref(req.ThumbnailURL))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.playlistToSync(sess.UserKey, playlist))
}

func (s *Server) syncGetPlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	playlistID := r.PathValue("playlist_id")
	if !playlistIDPattern.MatchString(playlistID) {
		writeError(w, r, http.StatusBadRequest, "invalid playlist id")
		return
	}
	playlist, err := s.inv.Playlist(sess.SID, playlistID)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"playlist": s.playlistToSync(sess.UserKey, playlist),
		"videos":   s.playlistVideosToSync(playlist),
	})
}

func (s *Server) syncUpdatePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	playlistID := r.PathValue("playlist_id")
	var req createPlaylistRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	body := map[string]string{}
	if req.Title != "" {
		body["title"] = req.Title
	}
	body["description"] = req.Description
	if _, _, err := s.inv.do(sess.SID, http.MethodPatch, "/api/v1/auth/playlists/"+url.PathEscape(playlistID), body); err != nil {
		fail(w, r, err)
		return
	}
	if req.ThumbnailURL != nil {
		current, err := s.inv.Playlist(sess.SID, playlistID)
		if err == nil && *req.ThumbnailURL == s.playlistThumbnail(sess.UserKey, current) {
			req.ThumbnailURL = nil
		}
	}
	if req.ThumbnailURL != nil {
		_ = s.store.Update(func(data *storeData) error {
			user := s.store.userLocked(sess.UserKey)
			if *req.ThumbnailURL == "" {
				delete(user.PlaylistThumbnails, playlistID)
			} else {
				user.PlaylistThumbnails[playlistID] = *req.ThumbnailURL
			}
			return nil
		})
	}
	playlist, err := s.inv.Playlist(sess.SID, playlistID)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.playlistToSync(sess.UserKey, playlist))
}

func (s *Server) syncDeletePlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	playlistID := r.PathValue("playlist_id")
	if _, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/playlists/"+url.PathEscape(playlistID), nil); err != nil {
		fail(w, r, err)
		return
	}
	_ = s.store.Update(func(data *storeData) error {
		delete(s.store.userLocked(sess.UserKey).PlaylistThumbnails, playlistID)
		return nil
	})
	w.WriteHeader(http.StatusOK)
}

func (s *Server) syncAddToPlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var videos []syncVideo
	if err := decodeJSON(r, &videos); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := s.addVideosToPlaylist(sess, r.PathValue("playlist_id"), videos); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (s *Server) syncRemoveFromPlaylist(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	if err := s.removeVideoFromPlaylist(sess, r.PathValue("playlist_id"), r.PathValue("video_id"), -1); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) syncGetBookmarks(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	_, bookmarks, err := s.ownPlaylists(sess)
	if err != nil {
		fail(w, r, err)
		return
	}
	byID := map[string]invPlaylist{}
	ids := make([]string, 0, len(bookmarks))
	for _, playlist := range bookmarks {
		byID[playlist.PlaylistID] = playlist
		ids = append(ids, playlist.PlaylistID)
	}
	out := parallelMap(s.cfg.MetadataWorkers, ids, func(playlistID string) map[string]any {
		return s.bookmarkToSync(sess, byID[playlistID])
	})
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) syncGetBookmark(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	playlistID := r.PathValue("playlist_id")
	_, bookmarks, err := s.ownPlaylists(sess)
	if err != nil {
		fail(w, r, err)
		return
	}
	for _, playlist := range bookmarks {
		if playlist.PlaylistID == playlistID {
			writeJSON(w, http.StatusOK, s.bookmarkToSync(sess, playlist))
			return
		}
	}
	writeError(w, r, http.StatusNotFound, "bookmark doesn't exist")
}

type bookmarkRequest struct {
	Playlist syncPlaylist `json:"playlist"`
	Uploader syncChannel  `json:"uploader"`
}

func (s *Server) syncCreateBookmark(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var req bookmarkRequest
	if err := decodeJSON(r, &req); err != nil || !playlistIDPattern.MatchString(req.Playlist.ID) {
		writeError(w, r, http.StatusBadRequest, "invalid playlist")
		return
	}
	s.store.PutPlaylist(PlaylistMeta{
		ID:           req.Playlist.ID,
		Title:        req.Playlist.Title,
		Description:  req.Playlist.Description,
		ThumbnailURL: deref(req.Playlist.ThumbnailURL),
		VideoCount:   req.Playlist.VideoCount,
		Uploader: ChannelMeta{
			ID:       req.Uploader.ID,
			Name:     req.Uploader.Name,
			Avatar:   deref(req.Uploader.Avatar),
			Verified: req.Uploader.Verified,
		},
	})
	_, bookmarks, err := s.ownPlaylists(sess)
	if err != nil {
		fail(w, r, err)
		return
	}
	for _, playlist := range bookmarks {
		if playlist.PlaylistID == req.Playlist.ID {
			writeJSON(w, http.StatusOK, s.bookmarkToSync(sess, playlist))
			return
		}
	}
	if _, _, err := s.inv.do(sess.SID, http.MethodGet, "/subscribe_playlist?list="+url.QueryEscape(req.Playlist.ID), nil); err != nil {
		fail(w, r, err)
		return
	}
	playlist := invPlaylist{
		PlaylistID:  req.Playlist.ID,
		Title:       req.Playlist.Title,
		Description: req.Playlist.Description,
		VideoCount:  req.Playlist.VideoCount,
	}
	writeJSON(w, http.StatusOK, s.bookmarkToSync(sess, playlist))
}

func (s *Server) syncDeleteBookmark(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	playlistID := r.PathValue("playlist_id")
	if _, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/playlists/"+url.PathEscape(playlistID), nil); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

type historyMetadata struct {
	AddedDate      int64  `json:"added_date"`
	WatchedState   string `json:"watched_state"`
	PositionMillis *int   `json:"position_millis"`
}

type historyItem struct {
	Video    syncVideo       `json:"video"`
	Metadata historyMetadata `json:"metadata"`
}

func (s *Server) mergedHistory(sess session) ([]historyItem, error) {
	ids, err := s.inv.History(sess.SID)
	if err != nil {
		return nil, err
	}
	user := s.store.User(sess.UserKey)
	now := time.Now().UnixMilli()
	entries := map[string]HistoryEntry{}
	order := map[string]int{}
	changed := false
	for i, videoID := range ids {
		order[videoID] = i
		entry, ok := user.History[videoID]
		if ok && !entry.Invidious {
			entry.Invidious = true
			user.History[videoID] = entry
			changed = true
		}
		if !ok {
			entry = HistoryEntry{AddedDate: now - int64(i)*1000, WatchedState: "completed", Invidious: true}
			user.History[videoID] = entry
			changed = true
		}
		entries[videoID] = entry
	}
	for videoID, entry := range user.History {
		if _, ok := entries[videoID]; !ok && !entry.Invidious {
			entries[videoID] = entry
			order[videoID] = len(ids) + 1
		}
	}
	if changed {
		_ = s.store.Update(func(data *storeData) error {
			stored := s.store.userLocked(sess.UserKey)
			for _, videoID := range ids {
				stored.History[videoID] = user.History[videoID]
			}
			return nil
		})
	}
	videoIDs := make([]string, 0, len(entries))
	for videoID := range entries {
		videoIDs = append(videoIDs, videoID)
	}
	sort.Slice(videoIDs, func(i, j int) bool {
		left, right := entries[videoIDs[i]], entries[videoIDs[j]]
		if left.AddedDate != right.AddedDate {
			return left.AddedDate > right.AddedDate
		}
		return order[videoIDs[i]] < order[videoIDs[j]]
	})
	items := make([]historyItem, len(videoIDs))
	for i, videoID := range videoIDs {
		entry := entries[videoID]
		items[i] = historyItem{
			Video: syncVideo{ID: videoID},
			Metadata: historyMetadata{
				AddedDate:      entry.AddedDate,
				WatchedState:   normalizeState(entry.WatchedState),
				PositionMillis: entry.PositionMillis,
			},
		}
	}
	return items, nil
}

func (s *Server) fillHistoryVideos(items []historyItem) []historyItem {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.Video.ID
	}
	videos := s.resolveVideos(ids)
	for i := range items {
		items[i].Video = videos[i]
	}
	return items
}

func (s *Server) syncGetWatchHistory(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	items, err := s.mergedHistory(sess)
	if err != nil {
		fail(w, r, err)
		return
	}
	state := strings.ToLower(r.URL.Query().Get("state"))
	if state != "" {
		filtered := items[:0]
		for _, item := range items {
			if item.Metadata.WatchedState == state {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	if r.URL.Query().Get("order") == "added_date_asc" {
		sort.Slice(items, func(i, j int) bool {
			return items[i].Metadata.AddedDate < items[j].Metadata.AddedDate
		})
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize < 1 {
		pageSize = 100
	}
	start := (page - 1) * pageSize
	if start > len(items) {
		start = len(items)
	}
	end := start + pageSize
	if end > len(items) {
		end = len(items)
	}
	writeJSON(w, http.StatusOK, s.fillHistoryVideos(items[start:end]))
}

func (s *Server) syncGetWatchHistoryItem(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	videoID := r.PathValue("video_id")
	items, err := s.mergedHistory(sess)
	if err != nil {
		fail(w, r, err)
		return
	}
	for _, item := range items {
		if item.Video.ID == videoID {
			writeJSON(w, http.StatusOK, s.fillHistoryVideos([]historyItem{item})[0])
			return
		}
	}
	writeError(w, r, http.StatusNotFound, "video not in watch history")
}

func (s *Server) saveHistoryEntry(sess session, videoID string, metadata historyMetadata) {
	entry := HistoryEntry{
		AddedDate:      metadata.AddedDate,
		WatchedState:   normalizeState(metadata.WatchedState),
		PositionMillis: metadata.PositionMillis,
	}
	if entry.AddedDate == 0 {
		entry.AddedDate = time.Now().UnixMilli()
	}
	if existing, ok := s.store.User(sess.UserKey).History[videoID]; ok && existing.Invidious {
		entry.Invidious = true
	}
	if entry.WatchedState == "watching" || entry.WatchedState == "completed" {
		if _, _, err := s.inv.do(sess.SID, http.MethodPost, "/api/v1/auth/history/"+url.PathEscape(videoID), nil); err == nil {
			entry.Invidious = true
		}
	}
	_ = s.store.Update(func(data *storeData) error {
		s.store.userLocked(sess.UserKey).History[videoID] = entry
		return nil
	})
}

func (s *Server) syncAddWatchHistory(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	var item historyItem
	if err := decodeJSON(r, &item); err != nil || !videoIDPattern.MatchString(item.Video.ID) {
		writeError(w, r, http.StatusBadRequest, "invalid watch history item")
		return
	}
	if item.Video.Title != "" {
		s.store.PutVideo(VideoMeta{
			ID:           item.Video.ID,
			Title:        item.Video.Title,
			Duration:     item.Video.Duration,
			UploadDate:   item.Video.UploadDate,
			ThumbnailURL: item.Video.ThumbnailURL,
			Uploader: ChannelMeta{
				ID:       item.Video.Uploader.ID,
				Name:     item.Video.Uploader.Name,
				Avatar:   deref(item.Video.Uploader.Avatar),
				Verified: item.Video.Uploader.Verified,
			},
		})
	}
	s.saveHistoryEntry(sess, item.Video.ID, item.Metadata)
	item.Metadata.WatchedState = normalizeState(item.Metadata.WatchedState)
	if item.Metadata.AddedDate == 0 {
		item.Metadata.AddedDate = time.Now().UnixMilli()
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) syncUpdateWatchHistoryItem(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	videoID := r.PathValue("video_id")
	if !videoIDPattern.MatchString(videoID) {
		writeError(w, r, http.StatusBadRequest, "invalid video id")
		return
	}
	var metadata historyMetadata
	if err := decodeJSON(r, &metadata); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	s.saveHistoryEntry(sess, videoID, metadata)
	metadata.WatchedState = normalizeState(metadata.WatchedState)
	writeJSON(w, http.StatusOK, metadata)
}

func (s *Server) syncRemoveWatchHistoryItem(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	videoID := r.PathValue("video_id")
	_, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/history/"+url.PathEscape(videoID), nil)
	if err != nil {
		if upstream, ok := err.(*upstreamError); !ok || upstream.Status != http.StatusConflict {
			fail(w, r, err)
			return
		}
	}
	_ = s.store.Update(func(data *storeData) error {
		delete(s.store.userLocked(sess.UserKey).History, videoID)
		return nil
	})
	w.WriteHeader(http.StatusOK)
}

func (s *Server) syncClearWatchHistory(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	_, _, err := s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/history", nil)
	if err != nil {
		fail(w, r, err)
		return
	}
	_ = s.store.Update(func(data *storeData) error {
		s.store.userLocked(sess.UserKey).History = map[string]HistoryEntry{}
		return nil
	})
	w.WriteHeader(http.StatusOK)
}