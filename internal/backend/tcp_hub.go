package backend

import (
	"bufio"
	"encoding/json"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"mangahub/internal/auth"
)

type TCPAuthMessage struct {
	Type      string `json:"type"`
	Token     string `json:"token"`
	SessionID string `json:"session_id,omitempty"`
}

type TCPProgressEvent struct {
	Type    string `json:"type"`
	MangaID string `json:"manga_id"`
	Chapter int32  `json:"chapter"`
	Version int64  `json:"version"`
	Status  string `json:"status,omitempty"`
}

type tcpSession struct {
	conn      net.Conn
	userID    int64
	sessionID string
	writeMu   sync.Mutex
}

func (s *tcpSession) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_, err = s.conn.Write(b)
	return err
}

type TCPHub struct {
	jwtSecret string
	mu        sync.RWMutex
	sessions  map[int64]map[*tcpSession]struct{}
	listener  net.Listener
}

func NewTCPHub(jwtSecret string) *TCPHub {
	return &TCPHub{
		jwtSecret: jwtSecret,
		sessions:  make(map[int64]map[*tcpSession]struct{}),
	}
}

func (h *TCPHub) ListenAndServe(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.listener = ln
	h.mu.Unlock()

	log.Printf("TCP Progress Hub listening on %s", addr)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if strings.Contains(err.Error(), "use of closed network connection") {
				return nil
			}
			log.Printf("[TCP] accept error: %v", err)
			continue
		}
		go h.handleConn(conn)
	}
}

func (h *TCPHub) Addr() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.listener == nil {
		return ""
	}
	return h.listener.Addr().String()
}

func (h *TCPHub) Close() error {
	h.mu.Lock()
	ln := h.listener
	h.mu.Unlock()
	if ln != nil {
		return ln.Close()
	}
	return nil
}

func (h *TCPHub) handleConn(conn net.Conn) {
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	var authMsg TCPAuthMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &authMsg); err != nil || authMsg.Type != "auth" {
		b, _ := json.Marshal(map[string]string{"type": "error", "message": "first message must be auth JSON"})
		_, _ = conn.Write(append(b, '\n'))
		return
	}

	claims, err := auth.ParseToken(h.jwtSecret, authMsg.Token)
	if err != nil {
		b, _ := json.Marshal(map[string]string{"type": "error", "message": "invalid token"})
		_, _ = conn.Write(append(b, '\n'))
		return
	}

	sess := &tcpSession{
		conn:      conn,
		userID:    claims.UserID,
		sessionID: authMsg.SessionID,
	}
	h.register(sess)
	defer h.unregister(sess)

	if err := sess.sendJSON(map[string]any{
		"type":       "auth_ok",
		"user_id":    claims.UserID,
		"session_id": authMsg.SessionID,
	}); err != nil {
		return
	}

	// Keep reading until client closes or errors; ignore keepalive/ping lines.
	for {
		if _, err := reader.ReadString('\n'); err != nil {
			return
		}
	}
}

func (h *TCPHub) register(s *tcpSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions[s.userID] == nil {
		h.sessions[s.userID] = make(map[*tcpSession]struct{})
	}
	h.sessions[s.userID][s] = struct{}{}
}

func (h *TCPHub) unregister(s *tcpSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set, ok := h.sessions[s.userID]; ok {
		delete(set, s)
		if len(set) == 0 {
			delete(h.sessions, s.userID)
		}
	}
}

// PublishProgress pushes a progress_updated event only to OTHER connected TCP sessions of the same user.
func (h *TCPHub) PublishProgress(userID int64, excludeSessionID string, ev TCPProgressEvent) int {
	h.mu.RLock()
	set := h.sessions[userID]
	targets := make([]*tcpSession, 0, len(set))
	for s := range set {
		if excludeSessionID != "" && s.sessionID == excludeSessionID {
			continue
		}
		targets = append(targets, s)
	}
	h.mu.RUnlock()

	sent := 0
	for _, s := range targets {
		if err := s.sendJSON(ev); err != nil {
			log.Printf("[TCP] write failed for user %d session %s: %v", userID, s.sessionID, err)
			_ = s.conn.Close()
			h.unregister(s)
		} else {
			sent++
		}
	}
	return sent
}
