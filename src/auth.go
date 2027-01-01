package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type Auth struct {
	key []byte
	ttl time.Duration
}

type claims struct {
	Subject string `json:"sub"`
	Issued  int64  `json:"iat"`
	Expires int64  `json:"exp"`
	Session string `json:"sid"`
}

type session struct {
	Username string
	SID      string
	UserKey  string
}

type contextKey int

const sessionContextKey contextKey = iota

func NewAuth(secret string, ttl time.Duration) *Auth {
	sum := sha256.Sum256([]byte(secret))
	return &Auth{key: sum[:], ttl: ttl}
}

func (a *Auth) userKey(username string) string {
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte("user:"))
	mac.Write([]byte(strings.ToLower(strings.TrimSpace(username))))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Auth) issue(username, sid string) (string, error) {
	encrypted, err := a.encrypt(sid)
	if err != nil {
		return "", err
	}
	now := time.Now()
	payload, err := json.Marshal(claims{
		Subject: strings.ToLower(strings.TrimSpace(username)),
		Issued:  now.Unix(),
		Expires: now.Add(a.ttl).Unix(),
		Session: encrypted,
	})
	if err != nil {
		return "", err
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body := base64.RawURLEncoding.EncodeToString(payload)
	signingInput := header + "." + body
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (a *Auth) verify(token string) (session, error) {
	token = strings.TrimSpace(strings.TrimPrefix(token, "Bearer "))
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return session{}, errors.New("invalid token")
	}
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	expected := mac.Sum(nil)
	actual, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(expected, actual) {
		return session{}, errors.New("invalid token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return session{}, errors.New("invalid token")
	}
	var c claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return session{}, errors.New("invalid token")
	}
	if c.Subject == "" || c.Expires < time.Now().Unix() {
		return session{}, errors.New("token expired, please log in again")
	}
	sid, err := a.decrypt(c.Session)
	if err != nil || sid == "" {
		return session{}, errors.New("invalid token")
	}
	return session{Username: c.Subject, SID: sid, UserKey: a.userKey(c.Subject)}, nil
}

func (a *Auth) encrypt(plaintext string) (string, error) {
	block, err := aes.NewCipher(a.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (a *Auth) decrypt(encoded string) (string, error) {
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(a.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(sealed) < gcm.NonceSize() {
		return "", fmt.Errorf("ciphertext too short")
	}
	plain, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func (s *Server) requireAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("Authorization")
		if token == "" {
			if cookie, err := r.Cookie("Authorization"); err == nil {
				token = cookie.Value
			}
		}
		if token == "" {
			token = r.URL.Query().Get("authToken")
		}
		sess, err := s.auth.verify(token)
		if err != nil {
			writeError(w, r, http.StatusUnauthorized, "invalid or missing authentication token")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), sessionContextKey, sess)))
	})
}

func sessionFrom(r *http.Request) session {
	sess, _ := r.Context().Value(sessionContextKey).(session)
	return sess
}