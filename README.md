# MangaHub (IT096IIU — Net-Centric Programming)

A networked manga discovery, reading-progress synchronization, notification, and live discussion system built in Go with three independently runnable programs: `cmd/catalog` (gRPC + SQLite), `cmd/backend` (Gin HTTP + WebSocket + TCP + UDP + SQLite + optional Redis), and `cmd/tui` (`tview` terminal client).

## Prerequisites

- Go 1.25 or later (`go1.27.5` verified)
- Optional for F07 caching: Redis server on `localhost:6379` (backend falls back cleanly to gRPC if Redis is unavailable)
- Optional for regenerating `.proto` stubs: `protoc`, `protoc-gen-go`, `protoc-gen-go-grpc`

## Configuration

Copy `.env.example` to `.env` if you wish to customize ports or secrets:

```bash
cp .env.example .env
```

Default ports:
- **HTTP + WebSocket**: `:8080`
- **TCP Progress Hub**: `:9090`
- **UDP Notification Server**: `:9091`
- **gRPC Catalog Service**: `:9092`
- **Redis (optional)**: `localhost:6379`

## Launch Commands (3 Separate Terminals)

1. **Start the gRPC Catalog Service** (auto-seeds 32 manga from `seed/manga.json` if `data/catalog.db` is empty):
   ```bash
   go run ./cmd/catalog
   ```

2. **Start the MangaHub Backend** (HTTP, WebSocket, TCP, UDP):
   ```bash
   go run ./cmd/backend
   ```

3. **Start one or more TUI Clients**:
   ```bash
   go run ./cmd/tui
   ```

## Demo Accounts & Admin Chapter Release Trigger

Register any user directly from the TUI `[Login / Register]` screen (e.g., `alice` / `secret123` and `bob` / `secret123`).

To trigger a demo new-chapter release (F04) that updates the Catalog via gRPC, invalidates Redis cache, and broadcasts a UDP `new_chapter` datagram to subscribed TUI clients:

```bash
curl.exe --% -X POST http://localhost:8080/api/admin/manga/one-piece/release -H "Content-Type: application/json" -H "X-Admin-Secret: mangahub-admin-demo" -d "{\"total_chapters\":1127}"
```

## Running Tests

```bash
go test -v -race ./...
```

## Known Limitations

- **UDP Best-Effort Delivery**: UDP notifications have no delivery acknowledgment or retry queue; offline or unsubscribed clients miss datagrams sent while disconnected.
- **TCP Progress Conflict Resolution**: Progress updates use a monotonically increasing server-side `version` counter rather than full CRDT/vector-clock conflict resolution.
- **No TLS/HTTPS**: Local demo configuration uses plaintext HTTP, WS, TCP, UDP, and insecure gRPC credentials; production deployment would require TLS termination.
