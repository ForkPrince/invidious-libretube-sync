package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type syncChannel struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Avatar   *string `json:"avatar"`
	Verified bool    `json:"verified"`
}

type syncVideo struct {
	ID           string      `json:"id"`
	Title        string      `json:"title"`
	Duration     int         `json:"duration"`
	UploadDate   int64       `json:"upload_date"`
	ThumbnailURL string      `json:"thumbnail_url"`
	Uploader     syncChannel `json:"uploader"`
}

type syncPlaylist struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	Description  string  `json:"description"`
	ThumbnailURL *string `json:"thumbnail_url"`
	VideoCount   int64   `json:"video_count"`
}

func stringPtr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func channelToSync(meta ChannelMeta) syncChannel {
	name := meta.Name
	if name == "" {
		name = meta.ID
	}
	return syncChannel{ID: meta.ID, Name: name, Avatar: stringPtr(meta.Avatar), Verified: meta.Verified}
}

func videoToSync(meta VideoMeta) syncVideo {
	thumb := meta.ThumbnailURL
	if thumb == "" {
		thumb = "https://i.ytimg.com/vi/" + meta.ID + "/mqdefault.jpg"
	}
	return syncVideo{
		ID:           meta.ID,
		Title:        meta.Title,
		Duration:     meta.Duration,
		UploadDate:   meta.UploadDate,
		ThumbnailURL: thumb,
		Uploader:     channelToSync(meta.Uploader),
	}
}

func (s *Server) resolveChannels(subscriptions []invSubscription) []syncChannel {
	metas := make([]ChannelMeta, len(subscriptions))
	var missing []string
	missingIndex := map[string][]int{}
	for i, sub := range subscriptions {
		meta := ChannelMeta{ID: sub.AuthorID, Name: sub.Author}
		if sub.AuthorVerified != nil {
			meta.Verified = *sub.AuthorVerified
		}
		if len(sub.AuthorThumbnails) > 0 {
			meta.Avatar = absolutize(s.inv.base, pickThumbnail(sub.AuthorThumbnails, 176))
		}
		if cached, ok := s.store.Channel(sub.AuthorID); ok {
			if meta.Name == "" {
				meta.Name = cached.Name
			}
			if meta.Avatar == "" {
				meta.Avatar = cached.Avatar
			}
			if sub.AuthorVerified == nil {
				meta.Verified = cached.Verified
			}
			metas[i] = meta
			continue
		}
		metas[i] = meta
		if s.cfg.FetchChannelMeta && (meta.Avatar == "" || sub.AuthorVerified == nil) {
			if _, seen := missingIndex[sub.AuthorID]; !seen {
				missing = append(missing, sub.AuthorID)
			}
			missingIndex[sub.AuthorID] = append(missingIndex[sub.AuthorID], i)
		}
	}
	if len(missing) > 0 {
		fetched := parallelMap(s.cfg.MetadataWorkers, missing, func(channelID string) ChannelMeta {
			meta, err := s.inv.ChannelMeta(channelID)
			if err != nil {
				return ChannelMeta{ID: channelID}
			}
			return meta
		})
		s.store.PutChannels(fetched)
		for _, meta := range fetched {
			if meta.Name == "" && meta.Avatar == "" {
				continue
			}
			for _, index := range missingIndex[meta.ID] {
				if metas[index].Name == "" {
					metas[index].Name = meta.Name
				}
				if metas[index].Avatar == "" {
					metas[index].Avatar = meta.Avatar
				}
				metas[index].Verified = meta.Verified
			}
		}
	}
	channels := make([]syncChannel, len(metas))
	for i, meta := range metas {
		channels[i] = channelToSync(meta)
	}
	return channels
}

func (s *Server) resolveChannel(channelID, fallbackName string) syncChannel {
	if cached, ok := s.store.Channel(channelID); ok {
		if cached.Name == "" {
			cached.Name = fallbackName
		}
		return channelToSync(cached)
	}
	if s.cfg.FetchChannelMeta {
		if meta, err := s.inv.ChannelMeta(channelID); err == nil {
			s.store.PutChannel(meta)
			return channelToSync(meta)
		}
	}
	return channelToSync(ChannelMeta{ID: channelID, Name: fallbackName})
}

func (s *Server) resolveVideos(videoIDs []string) []syncVideo {
	metas := make([]VideoMeta, len(videoIDs))
	var missing []string
	missingIndex := map[string][]int{}
	for i, videoID := range videoIDs {
		if cached, ok := s.store.Video(videoID); ok {
			metas[i] = cached
			continue
		}
		metas[i] = VideoMeta{ID: videoID, Title: videoID, Duration: -1}
		if s.cfg.FetchVideoMeta {
			if _, seen := missingIndex[videoID]; !seen {
				missing = append(missing, videoID)
			}
			missingIndex[videoID] = append(missingIndex[videoID], i)
		}
	}
	if len(missing) > 0 {
		fetched := parallelMap(s.cfg.MetadataWorkers, missing, func(videoID string) VideoMeta {
			meta, err := s.inv.VideoMeta(videoID)
			if err != nil {
				return VideoMeta{ID: videoID}
			}
			return meta
		})
		s.store.PutVideos(fetched)
		for _, meta := range fetched {
			if meta.Title == "" {
				continue
			}
			for _, index := range missingIndex[meta.ID] {
				metas[index] = meta
			}
		}
	}
	videos := make([]syncVideo, len(metas))
	for i, meta := range metas {
		videos[i] = videoToSync(meta)
	}
	return videos
}

func (s *Server) playlistThumbnail(userKey string, playlist invPlaylist) string {
	if override := s.store.User(userKey).PlaylistThumbnails[playlist.PlaylistID]; override != "" {
		return override
	}
	if playlist.PlaylistThumbnail != "" {
		return absolutize(s.inv.base, playlist.PlaylistThumbnail)
	}
	if len(playlist.Videos) > 0 && playlist.Videos[0].VideoID != "" {
		return "https://i.ytimg.com/vi/" + playlist.Videos[0].VideoID + "/mqdefault.jpg"
	}
	if cached, ok := s.store.Playlist(playlist.PlaylistID); ok {
		return cached.ThumbnailURL
	}
	return ""
}

func (s *Server) playlistToSync(userKey string, playlist invPlaylist) syncPlaylist {
	return syncPlaylist{
		ID:           playlist.PlaylistID,
		Title:        playlist.Title,
		Description:  playlist.Description,
		ThumbnailURL: stringPtr(s.playlistThumbnail(userKey, playlist)),
		VideoCount:   playlist.VideoCount,
	}
}

func (s *Server) playlistVideosToSync(playlist invPlaylist) []syncVideo {
	videos := make([]syncVideo, 0, len(playlist.Videos))
	for _, video := range playlist.Videos {
		meta := VideoMeta{
			ID:           video.VideoID,
			Title:        video.Title,
			Duration:     video.LengthSeconds,
			UploadDate:   video.Published * 1000,
			ThumbnailURL: absolutize(s.inv.base, pickThumbnail(video.Thumbnails, 320)),
			Uploader:     ChannelMeta{ID: video.AuthorID, Name: video.Author},
		}
		if cached, ok := s.store.Video(video.VideoID); ok {
			if meta.UploadDate == 0 {
				meta.UploadDate = cached.UploadDate
			}
			if meta.Uploader.Avatar == "" {
				meta.Uploader.Avatar = cached.Uploader.Avatar
				meta.Uploader.Verified = cached.Uploader.Verified
			}
			if meta.Title == "" {
				meta.Title = cached.Title
			}
			if meta.Duration == 0 {
				meta.Duration = cached.Duration
			}
		}
		videos = append(videos, videoToSync(meta))
	}
	return videos
}

func (s *Server) ownPlaylists(sess session) ([]invPlaylist, []invPlaylist, error) {
	playlists, err := s.inv.Playlists(sess.SID)
	if err != nil {
		return nil, nil, err
	}
	var own, bookmarks []invPlaylist
	for _, playlist := range playlists {
		if isOwnPlaylist(playlist.PlaylistID) {
			own = append(own, playlist)
		} else {
			bookmarks = append(bookmarks, playlist)
		}
	}
	if own == nil {
		own = []invPlaylist{}
	}
	if bookmarks == nil {
		bookmarks = []invPlaylist{}
	}
	return own, bookmarks, nil
}

func (s *Server) bookmarkToSync(sess session, playlist invPlaylist) map[string]any {
	meta, cached := s.store.Playlist(playlist.PlaylistID)
	if !cached {
		if full, err := s.inv.Playlist(sess.SID, playlist.PlaylistID); err == nil {
			meta = PlaylistMeta{
				ID:           full.PlaylistID,
				Title:        full.Title,
				Description:  full.Description,
				ThumbnailURL: absolutize(s.inv.base, full.PlaylistThumbnail),
				VideoCount:   full.VideoCount,
				Uploader: ChannelMeta{
					ID:     full.AuthorID,
					Name:   full.Author,
					Avatar: absolutize(s.inv.base, pickThumbnail(full.AuthorThumbnails, 176)),
				},
			}
			if meta.ThumbnailURL == "" && len(full.Videos) > 0 {
				meta.ThumbnailURL = "https://i.ytimg.com/vi/" + full.Videos[0].VideoID + "/mqdefault.jpg"
			}
			s.store.PutPlaylist(meta)
			cached = true
		}
	}
	title := playlist.Title
	if title == "" {
		title = meta.Title
	}
	description := playlist.Description
	if description == "" {
		description = meta.Description
	}
	thumbnail := s.playlistThumbnail(sess.UserKey, playlist)
	if thumbnail == "" {
		thumbnail = meta.ThumbnailURL
	}
	count := playlist.VideoCount
	if count == 0 {
		count = meta.VideoCount
	}
	return map[string]any{
		"playlist": map[string]any{
			"id":            playlist.PlaylistID,
			"title":         title,
			"description":   description,
			"thumbnail_url": stringPtr(thumbnail),
			"video_count":   count,
		},
		"uploader": channelToSync(meta.Uploader),
	}
}

func (s *Server) createPlaylist(sess session, title, description, thumbnail string) (invPlaylist, error) {
	_, raw, err := s.inv.do(sess.SID, http.MethodPost, "/api/v1/auth/playlists", map[string]string{
		"title":   title,
		"privacy": "private",
	})
	if err != nil {
		return invPlaylist{}, err
	}
	var created struct {
		Title      string `json:"title"`
		PlaylistID string `json:"playlistId"`
	}
	if err := decodeBytes(raw, &created); err != nil {
		return invPlaylist{}, err
	}
	playlist := invPlaylist{Title: created.Title, PlaylistID: created.PlaylistID, Description: description}
	if description != "" {
		if _, _, err := s.inv.do(sess.SID, http.MethodPatch, "/api/v1/auth/playlists/"+url.PathEscape(created.PlaylistID), map[string]string{"description": description}); err != nil {
			return playlist, err
		}
	}
	if thumbnail != "" {
		_ = s.store.Update(func(data *storeData) error {
			s.store.userLocked(sess.UserKey).PlaylistThumbnails[created.PlaylistID] = thumbnail
			return nil
		})
	}
	return playlist, nil
}

func (s *Server) addVideosToPlaylist(sess session, playlistID string, videos []syncVideo) error {
	existing := map[string]bool{}
	if playlist, err := s.inv.Playlist(sess.SID, playlistID); err == nil {
		for _, video := range playlist.Videos {
			existing[video.VideoID] = true
		}
	}
	for _, video := range videos {
		if video.Title != "" && videoIDPattern.MatchString(video.ID) {
			s.store.PutVideo(VideoMeta{
				ID:           video.ID,
				Title:        video.Title,
				Duration:     video.Duration,
				UploadDate:   video.UploadDate,
				ThumbnailURL: video.ThumbnailURL,
				Uploader: ChannelMeta{
					ID:       video.Uploader.ID,
					Name:     video.Uploader.Name,
					Avatar:   deref(video.Uploader.Avatar),
					Verified: video.Uploader.Verified,
				},
			})
		}
		if existing[video.ID] {
			continue
		}
		if !videoIDPattern.MatchString(video.ID) {
			return &upstreamError{Status: http.StatusBadRequest, Message: fmt.Sprintf("invalid video id %q", video.ID)}
		}
		_, _, err := s.inv.do(sess.SID, http.MethodPost, "/api/v1/auth/playlists/"+url.PathEscape(playlistID)+"/videos", map[string]string{"videoId": video.ID})
		if err != nil {
			if upstream, ok := err.(*upstreamError); ok && upstream.Status == http.StatusConflict {
				existing[video.ID] = true
				continue
			}
			return err
		}
		existing[video.ID] = true
	}
	return nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (s *Server) removeVideoFromPlaylist(sess session, playlistID, videoID string, index int) error {
	playlist, err := s.inv.Playlist(sess.SID, playlistID)
	if err != nil {
		return err
	}
	var target *invPlaylistVideo
	if index >= 0 && index < len(playlist.Videos) {
		target = &playlist.Videos[index]
	} else {
		for i := range playlist.Videos {
			if playlist.Videos[i].VideoID == videoID {
				target = &playlist.Videos[i]
				break
			}
		}
	}
	if target == nil {
		return &upstreamError{Status: http.StatusNotFound, Message: "video is not in this playlist"}
	}
	if target.IndexID == "" {
		return &upstreamError{Status: http.StatusBadGateway, Message: "Invidious did not return an index id for this playlist video"}
	}
	_, _, err = s.inv.do(sess.SID, http.MethodDelete, "/api/v1/auth/playlists/"+url.PathEscape(playlistID)+"/videos/"+url.PathEscape(target.IndexID), nil)
	return err
}

func decodeBytes(raw []byte, target any) error {
	if err := json.Unmarshal(raw, target); err != nil {
		return &upstreamError{Status: http.StatusBadGateway, Message: "invalid response from Invidious"}
	}
	return nil
}

func normalizeState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "planned", "watching", "completed", "dropped":
		return strings.ToLower(strings.TrimSpace(state))
	default:
		return "completed"
	}
}