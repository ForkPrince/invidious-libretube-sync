package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type ChannelMeta struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Avatar   string `json:"avatar,omitempty"`
	Verified bool   `json:"verified"`
	Updated  int64  `json:"updated,omitempty"`
}

type VideoMeta struct {
	ID           string      `json:"id"`
	Title        string      `json:"title"`
	Duration     int         `json:"duration"`
	UploadDate   int64       `json:"upload_date"`
	ThumbnailURL string      `json:"thumbnail_url"`
	Uploader     ChannelMeta `json:"uploader"`
	Updated      int64       `json:"updated,omitempty"`
}

type PlaylistMeta struct {
	ID           string      `json:"id"`
	Title        string      `json:"title"`
	Description  string      `json:"description"`
	ThumbnailURL string      `json:"thumbnail_url,omitempty"`
	VideoCount   int64       `json:"video_count"`
	Uploader     ChannelMeta `json:"uploader"`
	Updated      int64       `json:"updated,omitempty"`
}

type Group struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Channels []string `json:"channels"`
}

type HistoryEntry struct {
	AddedDate      int64  `json:"added_date"`
	WatchedState   string `json:"watched_state"`
	PositionMillis *int   `json:"position_millis,omitempty"`
	Invidious      bool   `json:"invidious,omitempty"`
}

type UserData struct {
	Groups             []Group                 `json:"groups,omitempty"`
	History            map[string]HistoryEntry `json:"history,omitempty"`
	PlaylistThumbnails map[string]string       `json:"playlist_thumbnails,omitempty"`
}

type PipedPlaylistSnapshot struct {
	Owner          string      `json:"owner"`
	PlaylistID     string      `json:"playlist_id"`
	Name           string      `json:"name"`
	Description    string      `json:"description"`
	ThumbnailURL   string      `json:"thumbnail_url,omitempty"`
	Uploader       string      `json:"uploader,omitempty"`
	UploaderURL    string      `json:"uploader_url,omitempty"`
	UploaderAvatar string      `json:"uploader_avatar,omitempty"`
	VideoCount     int64       `json:"video_count"`
	Videos         []syncVideo `json:"videos"`
	Updated        int64       `json:"updated,omitempty"`
}

type storeData struct {
	Users          map[string]*UserData             `json:"users"`
	Channels       map[string]ChannelMeta           `json:"channels"`
	Videos         map[string]VideoMeta             `json:"videos"`
	Playlists      map[string]PlaylistMeta          `json:"playlists"`
	PipedPlaylists map[string]PipedPlaylistSnapshot `json:"piped_playlists,omitempty"`
}

type Store struct {
	mu   sync.Mutex
	path string
	data storeData
}

func OpenStore(path string) (*Store, error) {
	store := &Store{path: path}
	store.data = storeData{
		Users:          map[string]*UserData{},
		Channels:       map[string]ChannelMeta{},
		Videos:         map[string]VideoMeta{},
		Playlists:      map[string]PlaylistMeta{},
		PipedPlaylists: map[string]PipedPlaylistSnapshot{},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return nil, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &store.data); err != nil {
			return nil, err
		}
	}
	if store.data.Users == nil {
		store.data.Users = map[string]*UserData{}
	}
	if store.data.Channels == nil {
		store.data.Channels = map[string]ChannelMeta{}
	}
	if store.data.Videos == nil {
		store.data.Videos = map[string]VideoMeta{}
	}
	if store.data.Playlists == nil {
		store.data.Playlists = map[string]PlaylistMeta{}
	}
	if store.data.PipedPlaylists == nil {
		store.data.PipedPlaylists = map[string]PipedPlaylistSnapshot{}
	}
	return store, nil
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) userLocked(key string) *UserData {
	user, ok := s.data.Users[key]
	if !ok {
		user = &UserData{}
		s.data.Users[key] = user
	}
	if user.History == nil {
		user.History = map[string]HistoryEntry{}
	}
	if user.PlaylistThumbnails == nil {
		user.PlaylistThumbnails = map[string]string{}
	}
	return user
}

func (s *Store) Update(fn func(*storeData) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := fn(&s.data); err != nil {
		return err
	}
	return s.saveLocked()
}

func (s *Store) User(key string) UserData {
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.userLocked(key)
	raw, _ := json.Marshal(user)
	var copy UserData
	_ = json.Unmarshal(raw, &copy)
	if copy.History == nil {
		copy.History = map[string]HistoryEntry{}
	}
	if copy.PlaylistThumbnails == nil {
		copy.PlaylistThumbnails = map[string]string{}
	}
	return copy
}

func fresh(updated int64, maxAge time.Duration) bool {
	return updated > 0 && time.Since(time.Unix(updated, 0)) < maxAge
}

func (s *Store) Channel(id string) (ChannelMeta, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, ok := s.data.Channels[id]
	return meta, ok && fresh(meta.Updated, 30*24*time.Hour)
}

func (s *Store) PutChannel(meta ChannelMeta) {
	s.PutChannels([]ChannelMeta{meta})
}

func (s *Store) PutChannels(metas []ChannelMeta) {
	now := time.Now().Unix()
	_ = s.Update(func(data *storeData) error {
		for _, meta := range metas {
			if meta.ID == "" {
				continue
			}
			meta.Updated = now
			existing := data.Channels[meta.ID]
			if meta.Name == "" {
				meta.Name = existing.Name
			}
			if meta.Avatar == "" {
				meta.Avatar = existing.Avatar
			}
			data.Channels[meta.ID] = meta
		}
		return nil
	})
}

func (s *Store) Video(id string) (VideoMeta, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, ok := s.data.Videos[id]
	return meta, ok && meta.Title != "" && fresh(meta.Updated, 90*24*time.Hour)
}

func (s *Store) PutVideo(meta VideoMeta) {
	s.PutVideos([]VideoMeta{meta})
}

func (s *Store) PutVideos(metas []VideoMeta) {
	now := time.Now().Unix()
	_ = s.Update(func(data *storeData) error {
		for _, meta := range metas {
			if meta.ID == "" || meta.Title == "" {
				continue
			}
			meta.Updated = now
			data.Videos[meta.ID] = meta
			if meta.Uploader.ID != "" {
				uploader := meta.Uploader
				uploader.Updated = now
				existing := data.Channels[uploader.ID]
				if uploader.Name == "" {
					uploader.Name = existing.Name
				}
				if uploader.Avatar == "" {
					uploader.Avatar = existing.Avatar
				}
				data.Channels[uploader.ID] = uploader
			}
		}
		return nil
	})
}

func (s *Store) Playlist(id string) (PlaylistMeta, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, ok := s.data.Playlists[id]
	return meta, ok && fresh(meta.Updated, 7*24*time.Hour)
}

func (s *Store) PutPlaylist(meta PlaylistMeta) {
	if meta.ID == "" {
		return
	}
	meta.Updated = time.Now().Unix()
	_ = s.Update(func(data *storeData) error {
		data.Playlists[meta.ID] = meta
		return nil
	})
}
func (s *Store) PipedPlaylist(id string) (PipedPlaylistSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot, ok := s.data.PipedPlaylists[id]
	return snapshot, ok
}

func (s *Store) PutPipedPlaylist(id string, snapshot PipedPlaylistSnapshot) {
	_ = s.Update(func(data *storeData) error {
		if data.PipedPlaylists == nil {
			data.PipedPlaylists = map[string]PipedPlaylistSnapshot{}
		}
		data.PipedPlaylists[id] = snapshot
		return nil
	})
}

func (s *Store) DeletePipedPlaylist(id string) {
	_ = s.Update(func(data *storeData) error {
		delete(data.PipedPlaylists, id)
		return nil
	})
}
