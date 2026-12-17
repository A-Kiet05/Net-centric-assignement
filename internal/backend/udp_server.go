package backend

import (
	"encoding/json"
	"log"
	"net"
	"strings"
	"sync"

	"mangahub/internal/auth"
)

type UDPControlMessage struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

type UDPChapterEvent struct {
	Type    string `json:"type"`
	MangaID string `json:"manga_id"`
	Title   string `json:"title,omitempty"`
	Chapter int32  `json:"chapter"`
}

type UDPServer struct {
	jwtSecret   string
	conn        *net.UDPConn
	mu          sync.RWMutex
	subscribers map[string]*net.UDPAddr // key: addr.String()
}

func NewUDPServer(jwtSecret string) *UDPServer {
	return &UDPServer{
		jwtSecret:   jwtSecret,
		subscribers: make(map[string]*net.UDPAddr),
	}
}

func (u *UDPServer) ListenAndServe(addr string) error {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return err
	}
	u.mu.Lock()
	u.conn = conn
	u.mu.Unlock()

	log.Printf("UDP Notification Server listening on %s", addr)
	buf := make([]byte, 4096)
	for {
		n, remoteAddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			if strings.Contains(err.Error(), "use of closed network connection") {
				return nil
			}
			log.Printf("[UDP] read error: %v", err)
			continue
		}
		u.handleDatagram(buf[:n], remoteAddr)
	}
}

func (u *UDPServer) Addr() string {
	u.mu.RLock()
	defer u.mu.RUnlock()
	if u.conn == nil {
		return ""
	}
	return u.conn.LocalAddr().String()
}

func (u *UDPServer) Close() error {
	u.mu.Lock()
	c := u.conn
	u.mu.Unlock()
	if c != nil {
		return c.Close()
	}
	return nil
}

func (u *UDPServer) SubscriberCount() int {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return len(u.subscribers)
}

func (u *UDPServer) handleDatagram(data []byte, remoteAddr *net.UDPAddr) {
	var msg UDPControlMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		u.reply(remoteAddr, map[string]string{"type": "error", "message": "invalid json"})
		return
	}

	claims, err := auth.ParseToken(u.jwtSecret, msg.Token)
	if err != nil {
		u.reply(remoteAddr, map[string]string{"type": "error", "message": "unauthorized"})
		return
	}

	key := remoteAddr.String()
	switch msg.Type {
	case "subscribe":
		u.mu.Lock()
		addrCopy := *remoteAddr
		u.subscribers[key] = &addrCopy
		u.mu.Unlock()
		u.reply(remoteAddr, map[string]any{
			"type":    "subscribed",
			"user_id": claims.UserID,
			"addr":    key,
		})
	case "unsubscribe":
		u.mu.Lock()
		delete(u.subscribers, key)
		u.mu.Unlock()
		u.reply(remoteAddr, map[string]any{
			"type":    "unsubscribed",
			"user_id": claims.UserID,
		})
	default:
		u.reply(remoteAddr, map[string]string{"type": "error", "message": "unknown udp message type"})
	}
}

func (u *UDPServer) reply(addr *net.UDPAddr, v any) {
	u.mu.RLock()
	c := u.conn
	u.mu.RUnlock()
	if c == nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	if _, err := c.WriteToUDP(b, addr); err != nil {
		log.Printf("[UDP] reply to %s failed: %v", addr.String(), err)
	}
}

// BroadcastNewChapter sends a best-effort UDP datagram to all subscribed clients.
func (u *UDPServer) BroadcastNewChapter(mangaID, title string, chapter int32) int {
	ev := UDPChapterEvent{
		Type:    "new_chapter",
		MangaID: mangaID,
		Title:   title,
		Chapter: chapter,
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return 0
	}

	u.mu.RLock()
	c := u.conn
	targets := make([]*net.UDPAddr, 0, len(u.subscribers))
	for _, addr := range u.subscribers {
		targets = append(targets, addr)
	}
	u.mu.RUnlock()

	if c == nil {
		return 0
	}

	sent := 0
	for _, addr := range targets {
		if _, err := c.WriteToUDP(b, addr); err != nil {
			log.Printf("[UDP] best-effort send to %s failed (continuing): %v", addr.String(), err)
		} else {
			sent++
		}
	}
	return sent
}
