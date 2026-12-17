package backend

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type WSChatMessage struct {
	Type      string `json:"type"`
	Room      string `json:"room"`
	Sender    string `json:"sender,omitempty"`
	Text      string `json:"text"`
	Timestamp string `json:"timestamp,omitempty"`
}

type wsClient struct {
	hub      *WSHub
	conn     *websocket.Conn
	room     string
	username string
	send     chan []byte
}

type WSHub struct {
	mu       sync.RWMutex
	rooms    map[string]map[*wsClient]struct{}
	upgrader websocket.Upgrader
}

func NewWSHub() *WSHub {
	return &WSHub{
		rooms: make(map[string]map[*wsClient]struct{}),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
}

func (h *WSHub) Register(c *wsClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms[c.room] == nil {
		h.rooms[c.room] = make(map[*wsClient]struct{})
	}
	h.rooms[c.room][c] = struct{}{}
}

func (h *WSHub) Unregister(c *wsClient) {
	h.mu.Lock()
	if clients, ok := h.rooms[c.room]; ok {
		if _, exists := clients[c]; exists {
			delete(clients, c)
			close(c.send)
		}
		if len(clients) == 0 {
			delete(h.rooms, c.room)
		}
	}
	h.mu.Unlock()
}

func (h *WSHub) BroadcastToRoom(room string, payload []byte) {
	h.mu.RLock()
	clients := h.rooms[room]
	targets := make([]*wsClient, 0, len(clients))
	for c := range clients {
		targets = append(targets, c)
	}
	h.mu.RUnlock()

	for _, c := range targets {
		select {
		case c.send <- payload:
		default:
			// Slow/dead consumer: unregister safely
			go h.Unregister(c)
		}
	}
}

func (h *WSHub) RoomClientCount(room string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.rooms[room])
}

func (h *WSHub) ServeClient(w http.ResponseWriter, r *http.Request, username, room string) {
	room = strings.TrimSpace(room)
	if room == "" {
		room = "general"
	}
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[WS] upgrade error: %v", err)
		return
	}

	client := &wsClient{
		hub:      h,
		conn:     conn,
		room:     room,
		username: username,
		send:     make(chan []byte, 64),
	}
	h.Register(client)

	go client.writePump()
	client.readPump()
}

func (c *wsClient) readPump() {
	defer func() {
		c.hub.Unregister(c)
		_ = c.conn.Close()
	}()
	c.conn.SetReadLimit(8192)
	_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		return nil
	})

	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var msg WSChatMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		text := strings.TrimSpace(msg.Text)
		if text == "" {
			continue
		}
		// Enforce room membership server-side: client cannot spoof another room.
		out := WSChatMessage{
			Type:      "chat",
			Room:      c.room,
			Sender:    c.username,
			Text:      text,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
		b, err := json.Marshal(out)
		if err != nil {
			continue
		}
		c.hub.BroadcastToRoom(c.room, b)
	}
}

func (c *wsClient) writePump() {
	ticker := time.NewTicker(30 * time.Second)
	defer func() {
		ticker.Stop()
		_ = c.conn.Close()
	}()
	for {
		select {
		case msg, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
