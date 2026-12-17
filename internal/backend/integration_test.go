package backend_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangahub/internal/backend"
	"mangahub/internal/catalog"
	"mangahub/proto/catalogpb"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type testEnv struct {
	t           *testing.T
	httpSrv     *httptest.Server
	grpcSrv     *grpc.Server
	grpcLis     net.Listener
	grpcConn    *grpc.ClientConn
	catStore    *catalog.Store
	backStore   *backend.Store
	tcpHub      *backend.TCPHub
	udpSrv      *backend.UDPServer
	wsHub       *backend.WSHub
	cache       *backend.MangaCache
	adminSecret string
}

func setupTestEnv(t *testing.T, redisEnabled bool, redisAddr string) *testEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dir := t.TempDir()
	catDB := filepath.Join(dir, "catalog.db")
	backDB := filepath.Join(dir, "backend.db")
	seedPath := filepath.Join("..", "..", "seed", "manga.json")

	catStore, err := catalog.NewStore(catDB)
	if err != nil {
		t.Fatalf("catalog store: %v", err)
	}
	if _, err := catStore.SeedIfEmpty(context.Background(), seedPath); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}

	grpcLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("grpc listen: %v", err)
	}
	grpcSrv := grpc.NewServer()
	catalogpb.RegisterCatalogServiceServer(grpcSrv, catalog.NewServer(catStore))
	go func() { _ = grpcSrv.Serve(grpcLis) }()

	grpcConn, err := grpc.NewClient(grpcLis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc dial: %v", err)
	}
	catClient := catalogpb.NewCatalogServiceClient(grpcConn)

	backStore, err := backend.NewStore(backDB)
	if err != nil {
		t.Fatalf("backend store: %v", err)
	}

	jwtSecret := "test-jwt-secret"
	adminSecret := "test-admin-secret"

	tcpHub := backend.NewTCPHub(jwtSecret)
	go func() { _ = tcpHub.ListenAndServe("127.0.0.1:0") }()

	udpSrv := backend.NewUDPServer(jwtSecret)
	go func() { _ = udpSrv.ListenAndServe("127.0.0.1:0") }()

	// Wait briefly for TCP/UDP listeners to bind
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if tcpHub.Addr() != "" && udpSrv.Addr() != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	cache := backend.NewMangaCache(redisEnabled, redisAddr, "", 30)
	wsHub := backend.NewWSHub()

	srv := backend.NewServer(
		backStore,
		catClient,
		cache,
		tcpHub,
		udpSrv,
		wsHub,
		jwtSecret,
		adminSecret,
		800*time.Millisecond,
	)
	httpSrv := httptest.NewServer(srv.Router())

	t.Cleanup(func() {
		httpSrv.Close()
		_ = tcpHub.Close()
		_ = udpSrv.Close()
		_ = cache.Close()
		_ = grpcConn.Close()
		grpcSrv.Stop()
		_ = backStore.Close()
		_ = catStore.Close()
	})

	return &testEnv{
		t:           t,
		httpSrv:     httpSrv,
		grpcSrv:     grpcSrv,
		grpcLis:     grpcLis,
		grpcConn:    grpcConn,
		catStore:    catStore,
		backStore:   backStore,
		tcpHub:      tcpHub,
		udpSrv:      udpSrv,
		wsHub:       wsHub,
		cache:       cache,
		adminSecret: adminSecret,
	}
}

func doReq(t *testing.T, method, fullURL, token string, body any, headers map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req, err := http.NewRequest(method, fullURL, &buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http do %s %s: %v", method, fullURL, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func registerUser(t *testing.T, baseURL, username, password string) string {
	t.Helper()
	resp, out := doReq(t, "POST", baseURL+"/api/auth/register", "", map[string]string{
		"username": username,
		"password": password,
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register %s failed: %d %v", username, resp.StatusCode, out)
	}
	return out["token"].(string)
}

func TestF01_AuthAndIsolation(t *testing.T) {
	env := setupTestEnv(t, false, "")
	base := env.httpSrv.URL

	tokA := registerUser(t, base, "alice", "secret123")
	tokB := registerUser(t, base, "bob", "secret123")

	// Duplicate registration -> 409
	resp, _ := doReq(t, "POST", base+"/api/auth/register", "", map[string]string{
		"username": "alice", "password": "secret123",
	}, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got %d", resp.StatusCode)
	}

	// Wrong password -> 401
	resp, _ = doReq(t, "POST", base+"/api/auth/login", "", map[string]string{
		"username": "alice", "password": "wrong",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}

	// Unauthenticated library access -> 401
	resp, _ = doReq(t, "GET", base+"/api/library", "", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}

	// Alice adds One Piece; Bob's library must remain empty.
	resp, _ = doReq(t, "POST", base+"/api/library", tokA, map[string]string{
		"manga_id": "one-piece", "status": "reading",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}

	resp, outB := doReq(t, "GET", base+"/api/library", tokB, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	itemsB := outB["items"].([]any)
	if len(itemsB) != 0 {
		t.Fatalf("expected Bob's library empty, got %d items", len(itemsB))
	}
}

func TestF02_F06_CatalogGRPCAndUnavailable(t *testing.T) {
	env := setupTestEnv(t, false, "")
	base := env.httpSrv.URL

	// Normal search
	resp, out := doReq(t, "GET", base+"/api/manga?q=Death", "", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if len(out["items"].([]any)) == 0 {
		t.Fatal("expected search results for Death")
	}

	// Unknown manga -> 404
	resp, _ = doReq(t, "GET", base+"/api/manga/does-not-exist", "", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", resp.StatusCode)
	}

	// Stop gRPC catalog service -> bounded 503 instead of hanging
	env.grpcSrv.Stop()
	start := time.Now()
	resp, _ = doReq(t, "GET", base+"/api/manga?q=Naruto", "", nil, nil)
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when catalog stopped, got %d", resp.StatusCode)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected bounded error <2s, took %v", elapsed)
	}
}

func dialTCPAndAuth(t *testing.T, addr, token, sessionID string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("tcp dial: %v", err)
	}
	authMsg, _ := json.Marshal(backend.TCPAuthMessage{
		Type:      "auth",
		Token:     token,
		SessionID: sessionID,
	})
	if _, err := conn.Write(append(authMsg, '\n')); err != nil {
		t.Fatalf("tcp write auth: %v", err)
	}
	r := bufio.NewReader(conn)
	line, err := r.ReadString('\n')
	if err != nil || !strings.Contains(line, "auth_ok") {
		t.Fatalf("expected auth_ok, got %q err=%v", line, err)
	}
	return conn, r
}

func TestF03_LibraryProgressAndTCPPush(t *testing.T) {
	env := setupTestEnv(t, false, "")
	base := env.httpSrv.URL

	tokA := registerUser(t, base, "alice", "secret123")
	tokC := registerUser(t, base, "charlie", "secret123")

	// Add manga for Alice
	resp, _ := doReq(t, "POST", base+"/api/library", tokA, map[string]string{
		"manga_id": "naruto", "status": "reading",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add library: %d", resp.StatusCode)
	}

	// Reject chapter > total_chapters (Naruto has 700)
	resp, _ = doReq(t, "PUT", base+"/api/library/naruto/progress", tokA, map[string]any{
		"current_chapter": 9999,
	}, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for chapter > total_chapters, got %d", resp.StatusCode)
	}

	// Open two TCP sessions for Alice (A and B) + one for Charlie (C)
	connA, rA := dialTCPAndAuth(t, env.tcpHub.Addr(), tokA, "sess-A")
	defer connA.Close()
	connB, rB := dialTCPAndAuth(t, env.tcpHub.Addr(), tokA, "sess-B")
	defer connB.Close()
	connC, rC := dialTCPAndAuth(t, env.tcpHub.Addr(), tokC, "sess-C")
	defer connC.Close()

	// Alice updates chapter from session A -> B must receive, A and C must NOT
	resp, _ = doReq(t, "PUT", base+"/api/library/naruto/progress", tokA, map[string]any{
		"current_chapter": 42,
		"session_id":      "sess-A",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update progress: %d", resp.StatusCode)
	}

	_ = connB.SetReadDeadline(time.Now().Add(2 * time.Second))
	lineB, err := rB.ReadString('\n')
	if err != nil {
		t.Fatalf("session B did not receive TCP push: %v", err)
	}
	var ev backend.TCPProgressEvent
	if err := json.Unmarshal([]byte(lineB), &ev); err != nil {
		t.Fatalf("invalid json from TCP: %v", err)
	}
	if ev.Type != "progress_updated" || ev.MangaID != "naruto" || ev.Chapter != 42 || ev.Version != 2 {
		t.Fatalf("unexpected TCP event: %+v", ev)
	}

	// Verify C does not receive A's private event
	_ = connC.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if lineC, err := rC.ReadString('\n'); err == nil {
		t.Fatalf("charlie unexpectedly received alice's event: %s", lineC)
	}
	// Verify A does not receive its own echoed event
	_ = connA.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if lineA, err := rA.ReadString('\n'); err == nil {
		t.Fatalf("session A unexpectedly received its own event: %s", lineA)
	}
}

func TestF04_UDPChapterBroadcast(t *testing.T) {
	env := setupTestEnv(t, false, "")
	base := env.httpSrv.URL
	tok := registerUser(t, base, "alice", "secret123")

	raddr, err := net.ResolveUDPAddr("udp", env.udpSrv.Addr())
	if err != nil {
		t.Fatalf("resolve udp: %v", err)
	}

	sub1, _ := net.ListenUDP("udp", nil)
	defer sub1.Close()
	sub2, _ := net.ListenUDP("udp", nil)
	defer sub2.Close()
	unsub, _ := net.ListenUDP("udp", nil)
	defer unsub.Close()

	subMsg, _ := json.Marshal(backend.UDPControlMessage{Type: "subscribe", Token: tok})
	_, _ = sub1.WriteToUDP(subMsg, raddr)
	_, _ = sub2.WriteToUDP(subMsg, raddr)

	// Read subscribe acks
	buf := make([]byte, 2048)
	_ = sub1.SetReadDeadline(time.Now().Add(time.Second))
	_, _, _ = sub1.ReadFromUDP(buf)
	_ = sub2.SetReadDeadline(time.Now().Add(time.Second))
	_, _, _ = sub2.ReadFromUDP(buf)

	// Close sub2 to verify unavailable UDP receiver does not crash the server
	_ = sub2.Close()

	// Admin releases chapter 1126 of one-piece
	resp, out := doReq(t, "POST", base+"/api/admin/manga/one-piece/release", "", map[string]any{
		"total_chapters": 1126,
	}, map[string]string{"X-Admin-Secret": env.adminSecret})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("release chapter failed: %d %v", resp.StatusCode, out)
	}

	_ = sub1.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := sub1.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("sub1 did not receive UDP alert: %v", err)
	}
	var ev backend.UDPChapterEvent
	if err := json.Unmarshal(buf[:n], &ev); err != nil {
		t.Fatalf("unmarshal udp: %v", err)
	}
	if ev.Type != "new_chapter" || ev.MangaID != "one-piece" || ev.Chapter != 1126 {
		t.Fatalf("unexpected UDP event: %+v", ev)
	}

	// Unsubscribed client must NOT receive notification
	_ = unsub.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if n, _, err := unsub.ReadFromUDP(buf); err == nil {
		t.Fatalf("unsubscribed client received unexpected UDP datagram: %s", string(buf[:n]))
	}
}

func dialWS(t *testing.T, httpBase, token, room string) *websocket.Conn {
	t.Helper()
	u, _ := url.Parse(httpBase + "/ws")
	u.Scheme = "ws"
	q := u.Query()
	q.Set("token", token)
	q.Set("room", room)
	u.RawQuery = q.Encode()

	conn, _, err := websocket.DefaultDialer.Dial(u.String(), nil)
	if err != nil {
		t.Fatalf("ws dial %s: %v", room, err)
	}
	return conn
}

func TestF05_WebSocketRoomsAndDisconnect(t *testing.T) {
	env := setupTestEnv(t, false, "")
	base := env.httpSrv.URL

	tokA := registerUser(t, base, "alice", "secret123")
	tokB := registerUser(t, base, "bob", "secret123")
	tokC := registerUser(t, base, "charlie", "secret123")

	wsA := dialWS(t, base, tokA, "general")
	defer wsA.Close()
	wsB := dialWS(t, base, tokB, "general")
	wsC := dialWS(t, base, tokC, "spoiler-room")
	defer wsC.Close()

	// Alice sends message in general -> Bob receives, Charlie does NOT
	msg, _ := json.Marshal(backend.WSChatMessage{Type: "chat", Room: "general", Text: "Hello general!"})
	if err := wsA.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatalf("wsA write: %v", err)
	}

	_ = wsB.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, rawB, err := wsB.ReadMessage()
	if err != nil {
		t.Fatalf("wsB read: %v", err)
	}
	if !strings.Contains(string(rawB), "Hello general!") {
		t.Fatalf("unexpected wsB message: %s", string(rawB))
	}

	_ = wsC.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if _, rawC, err := wsC.ReadMessage(); err == nil {
		t.Fatalf("charlie in spoiler-room received general message: %s", string(rawC))
	}

	// Bob disconnects; Alice can still send without breaking the hub
	_ = wsB.Close()
	time.Sleep(50 * time.Millisecond)
	msg2, _ := json.Marshal(backend.WSChatMessage{Type: "chat", Room: "general", Text: "Still alive!"})
	if err := wsA.WriteMessage(websocket.TextMessage, msg2); err != nil {
		t.Fatalf("wsA write after Bob disconnect: %v", err)
	}
}

func TestPersistenceAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	backDB := filepath.Join(dir, "backend.db")

	s1, err := backend.NewStore(backDB)
	if err != nil {
		t.Fatalf("open s1: %v", err)
	}
	u, err := s1.CreateUser(context.Background(), "persist_user", "hashedpw", "user")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if _, err := s1.AddToLibrary(context.Background(), u.ID, "one-piece", "reading"); err != nil {
		t.Fatalf("add library: %v", err)
	}
	if _, err := s1.UpdateProgress(context.Background(), u.ID, "one-piece", 55, "reading"); err != nil {
		t.Fatalf("update progress: %v", err)
	}
	_ = s1.Close()

	// Reopen DB (simulates backend restart)
	s2, err := backend.NewStore(backDB)
	if err != nil {
		t.Fatalf("open s2: %v", err)
	}
	defer s2.Close()

	u2, err := s2.GetUserByUsername(context.Background(), "persist_user")
	if err != nil || u2.ID != u.ID {
		t.Fatalf("user did not persist: %v", err)
	}
	lib, err := s2.ListLibrary(context.Background(), u2.ID)
	if err != nil || len(lib) != 1 || lib[0].CurrentChapter != 55 || lib[0].Version != 2 {
		t.Fatalf("library progress did not persist: %+v err=%v", lib, err)
	}
}

func TestF07_RedisCacheAsideAndInvalidation(t *testing.T) {
	// Only run live Redis assertion if local redis-server is reachable on 127.0.0.1:6379
	conn, err := net.DialTimeout("tcp", "127.0.0.1:6379", 300*time.Millisecond)
	if err != nil {
		t.Skip("local redis-server not running on 127.0.0.1:6379; skipping live Redis test")
	}
	_ = conn.Close()

	env := setupTestEnv(t, true, "127.0.0.1:6379")
	base := env.httpSrv.URL

	// Ensure clean key before test
	env.cache.InvalidateManga(context.Background(), "bleach")

	// 1st request -> MISS
	resp1, _ := doReq(t, "GET", base+"/api/manga/bleach", "", nil, nil)
	if got := resp1.Header.Get("X-Cache"); got != "MISS" {
		t.Fatalf("expected X-Cache: MISS, got %q", got)
	}

	// 2nd request -> HIT
	resp2, _ := doReq(t, "GET", base+"/api/manga/bleach", "", nil, nil)
	if got := resp2.Header.Get("X-Cache"); got != "HIT" {
		t.Fatalf("expected X-Cache: HIT, got %q", got)
	}

	// Admin chapter release -> invalidates cache
	respRel, _ := doReq(t, "POST", base+"/api/admin/manga/bleach/release", "", map[string]any{
		"total_chapters": 687,
	}, map[string]string{"X-Admin-Secret": env.adminSecret})
	if respRel.StatusCode != http.StatusOK {
		t.Fatalf("release failed: %d", respRel.StatusCode)
	}

	// 3rd request -> MISS with updated chapter count
	resp3, out3 := doReq(t, "GET", base+"/api/manga/bleach", "", nil, nil)
	if got := resp3.Header.Get("X-Cache"); got != "MISS" {
		t.Fatalf("expected X-Cache: MISS after invalidation, got %q", got)
	}
	mangaMap := out3["manga"].(map[string]any)
	if int(mangaMap["total_chapters"].(float64)) != 687 {
		t.Fatalf("expected updated total_chapters=687, got %v", mangaMap["total_chapters"])
	}
	fmt.Println("Verified Redis cache-aside: MISS -> HIT -> release -> MISS (687)")
}
