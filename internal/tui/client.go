package tui

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"mangahub/internal/backend"
	"mangahub/internal/catalog"

	"github.com/gorilla/websocket"
)

type APIClient struct {
	BaseURL   string
	HTTP      *http.Client
	Token     string
	Username  string
	UserID    int64
	SessionID string
}

func NewAPIClient(baseURL string) *APIClient {
	return &APIClient{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		HTTP:      &http.Client{Timeout: 5 * time.Second},
		SessionID: fmt.Sprintf("tui-%d", time.Now().UnixNano()),
	}
}

type apiError struct {
	Error string `json:"error"`
}

func (c *APIClient) doJSON(method, path string, body any, out any) (http.Header, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.BaseURL+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.Header, err
	}
	if resp.StatusCode >= 400 {
		var ae apiError
		if err := json.Unmarshal(raw, &ae); err == nil && ae.Error != "" {
			return resp.Header, fmt.Errorf("HTTP %d: %s", resp.StatusCode, ae.Error)
		}
		return resp.Header, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.Header, err
		}
	}
	return resp.Header, nil
}

type authResp struct {
	User  backend.User `json:"user"`
	Token string       `json:"token"`
}

func (c *APIClient) Register(username, password string) error {
	var resp authResp
	_, err := c.doJSON("POST", "/api/auth/register", map[string]string{
		"username": username,
		"password": password,
	}, &resp)
	if err != nil {
		return err
	}
	c.Token = resp.Token
	c.Username = resp.User.Username
	c.UserID = resp.User.ID
	return nil
}

func (c *APIClient) Login(username, password string) error {
	var resp authResp
	_, err := c.doJSON("POST", "/api/auth/login", map[string]string{
		"username": username,
		"password": password,
	}, &resp)
	if err != nil {
		return err
	}
	c.Token = resp.Token
	c.Username = resp.User.Username
	c.UserID = resp.User.ID
	return nil
}

func (c *APIClient) SearchManga(query string) ([]catalog.Manga, error) {
	var resp struct {
		Items []catalog.Manga `json:"items"`
	}
	path := "/api/manga?q=" + url.QueryEscape(query)
	_, err := c.doJSON("GET", path, nil, &resp)
	return resp.Items, err
}

func (c *APIClient) GetManga(id string) (catalog.Manga, string, error) {
	var resp struct {
		Manga catalog.Manga `json:"manga"`
	}
	hdr, err := c.doJSON("GET", "/api/manga/"+url.PathEscape(id), nil, &resp)
	cacheHdr := ""
	if hdr != nil {
		cacheHdr = hdr.Get("X-Cache")
	}
	return resp.Manga, cacheHdr, err
}

func (c *APIClient) ListLibrary() ([]backend.LibraryEntry, error) {
	var resp struct {
		Items []backend.LibraryEntry `json:"items"`
	}
	_, err := c.doJSON("GET", "/api/library", nil, &resp)
	return resp.Items, err
}

func (c *APIClient) AddToLibrary(mangaID, status string) (backend.LibraryEntry, error) {
	var resp struct {
		Item backend.LibraryEntry `json:"item"`
	}
	_, err := c.doJSON("POST", "/api/library", map[string]string{
		"manga_id": mangaID,
		"status":   status,
	}, &resp)
	return resp.Item, err
}

func (c *APIClient) UpdateProgress(mangaID string, chapter int32, status string) (backend.LibraryEntry, error) {
	var resp struct {
		Item backend.LibraryEntry `json:"item"`
	}
	payload := map[string]any{
		"current_chapter": chapter,
		"session_id":      c.SessionID,
	}
	if status != "" {
		payload["status"] = status
	}
	_, err := c.doJSON("PUT", "/api/library/"+url.PathEscape(mangaID)+"/progress", payload, &resp)
	return resp.Item, err
}

func (c *APIClient) Health() (map[string]any, error) {
	var resp map[string]any
	_, err := c.doJSON("GET", "/api/health", nil, &resp)
	return resp, err
}

// StartTCPListener connects to the backend TCP hub, authenticates, and invokes onEvent for incoming progress updates.
func StartTCPListener(addr, token, sessionID string, onEvent func(backend.TCPProgressEvent), onStatus func(string)) (func(), error) {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}

	authBytes, _ := json.Marshal(backend.TCPAuthMessage{
		Type:      "auth",
		Token:     token,
		SessionID: sessionID,
	})
	if _, err := conn.Write(append(authBytes, '\n')); err != nil {
		_ = conn.Close()
		return nil, err
	}

	reader := bufio.NewReader(conn)
	ackLine, err := reader.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	var ack map[string]any
	if err := json.Unmarshal([]byte(ackLine), &ack); err != nil || ack["type"] != "auth_ok" {
		_ = conn.Close()
		return nil, fmt.Errorf("tcp auth failed: %s", strings.TrimSpace(ackLine))
	}
	if onStatus != nil {
		onStatus("TCP Connected")
	}

	go func() {
		defer func() {
			_ = conn.Close()
			if onStatus != nil {
				onStatus("TCP Disconnected")
			}
		}()
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			var ev backend.TCPProgressEvent
			if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &ev); err == nil && ev.Type == "progress_updated" {
				if onEvent != nil {
					onEvent(ev)
				}
			}
		}
	}()

	return func() { _ = conn.Close() }, nil
}

type UDPClient struct {
	conn       *net.UDPConn
	serverAddr *net.UDPAddr
	token      string
	mu         sync.Mutex
	subscribed bool
}

func NewUDPClient(serverAddrStr, token string) (*UDPClient, error) {
	raddr, err := net.ResolveUDPAddr("udp", serverAddrStr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, err
	}
	return &UDPClient{
		conn:       conn,
		serverAddr: raddr,
		token:      token,
	}, nil
}

func (u *UDPClient) Subscribe() error {
	b, _ := json.Marshal(backend.UDPControlMessage{Type: "subscribe", Token: u.token})
	_, err := u.conn.WriteToUDP(b, u.serverAddr)
	if err == nil {
		u.mu.Lock()
		u.subscribed = true
		u.mu.Unlock()
	}
	return err
}

func (u *UDPClient) Unsubscribe() error {
	b, _ := json.Marshal(backend.UDPControlMessage{Type: "unsubscribe", Token: u.token})
	_, err := u.conn.WriteToUDP(b, u.serverAddr)
	u.mu.Lock()
	u.subscribed = false
	u.mu.Unlock()
	return err
}

func (u *UDPClient) IsSubscribed() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.subscribed
}

func (u *UDPClient) Listen(onChapter func(backend.UDPChapterEvent), onAck func(string)) {
	buf := make([]byte, 4096)
	for {
		n, _, err := u.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		var raw map[string]any
		if err := json.Unmarshal(buf[:n], &raw); err != nil {
			continue
		}
		switch raw["type"] {
		case "new_chapter":
			var ev backend.UDPChapterEvent
			if err := json.Unmarshal(buf[:n], &ev); err == nil && onChapter != nil {
				onChapter(ev)
			}
		case "subscribed", "unsubscribed":
			if onAck != nil {
				onAck(fmt.Sprint(raw["type"]))
			}
		}
	}
}

func (u *UDPClient) Close() error {
	_ = u.Unsubscribe()
	return u.conn.Close()
}

type WSClient struct {
	conn *websocket.Conn
	room string
	mu   sync.Mutex
}

func ConnectWS(baseHTTPURL, token, room string, onMsg func(backend.WSChatMessage), onClose func(string)) (*WSClient, error) {
	u, err := url.Parse(strings.TrimRight(baseHTTPURL, "/") + "/ws")
	if err != nil {
		return nil, err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	q := u.Query()
	q.Set("token", token)
	q.Set("room", room)
	u.RawQuery = q.Encode()

	conn, _, err := websocket.DefaultDialer.Dial(u.String(), nil)
	if err != nil {
		return nil, err
	}
	client := &WSClient{conn: conn, room: room}

	go func() {
		defer func() {
			_ = conn.Close()
			if onClose != nil {
				onClose("WS Disconnected")
			}
		}()
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg backend.WSChatMessage
			if err := json.Unmarshal(raw, &msg); err == nil && onMsg != nil {
				onMsg(msg)
			}
		}
	}()

	return client, nil
}

func (w *WSClient) Send(text string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	b, _ := json.Marshal(backend.WSChatMessage{
		Type: "chat",
		Room: w.room,
		Text: text,
	})
	return w.conn.WriteMessage(websocket.TextMessage, b)
}

func (w *WSClient) Close() error {
	return w.conn.Close()
}
