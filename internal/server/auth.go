package server

import (
	"crypto/subtle"
	"errors"
	"net/http"
)

var (
	ErrMissingAuthKey = errors.New("missing X-Auth-Key header")
	ErrInvalidAuthKey = errors.New("invalid authentication key")
)

// authMiddleware checks the pre-shared key from the X-Auth-Key header only.
func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return s.authMiddlewareWithOptions(false, next)
}

// wsAuthMiddleware checks the pre-shared key from X-Auth-Key or the auth query parameter
// (required for browser WebSocket connections, which cannot set custom headers).
func (s *Server) wsAuthMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return s.authMiddlewareWithOptions(true, next)
}

func (s *Server) authMiddlewareWithOptions(allowQuery bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Skip auth check for the index page
		if r.URL.Path == "/" {
			next.ServeHTTP(w, r)
			return
		}

		// Try to get auth key from header (and optionally query parameter for WebSockets)
		authKey := r.Header.Get("X-Auth-Key")
		if authKey == "" && allowQuery {
			authKey = r.URL.Query().Get("auth")
		}

		if authKey == "" {
			http.Error(w, ErrMissingAuthKey.Error(), http.StatusUnauthorized)
			return
		}

		// Use constant-time comparison to prevent timing attacks
		if subtle.ConstantTimeCompare([]byte(authKey), []byte(s.authKey)) != 1 {
			http.Error(w, ErrInvalidAuthKey.Error(), http.StatusUnauthorized)
			return
		}

		next.ServeHTTP(w, r)
	}
}
