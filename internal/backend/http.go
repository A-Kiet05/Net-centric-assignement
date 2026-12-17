package backend

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"mangahub/internal/auth"
	"mangahub/internal/catalog"
	"mangahub/proto/catalogpb"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Server struct {
	store       *Store
	catalog     catalogpb.CatalogServiceClient
	cache       *MangaCache
	tcpHub      *TCPHub
	udpServer   *UDPServer
	wsHub       *WSHub
	jwtSecret   string
	adminSecret string
	grpcTimeout time.Duration
}

func NewServer(
	store *Store,
	catalogClient catalogpb.CatalogServiceClient,
	cache *MangaCache,
	tcpHub *TCPHub,
	udpServer *UDPServer,
	wsHub *WSHub,
	jwtSecret string,
	adminSecret string,
	grpcTimeout time.Duration,
) *Server {
	if grpcTimeout <= 0 {
		grpcTimeout = 2 * time.Second
	}
	return &Server{
		store:       store,
		catalog:     catalogClient,
		cache:       cache,
		tcpHub:      tcpHub,
		udpServer:   udpServer,
		wsHub:       wsHub,
		jwtSecret:   jwtSecret,
		adminSecret: adminSecret,
		grpcTimeout: grpcTimeout,
	}
}

func (s *Server) Router() *gin.Engine {
	r := gin.Default()

	r.GET("/api/health", s.handleHealth)
	r.POST("/api/auth/register", s.handleRegister)
	r.POST("/api/auth/login", s.handleLogin)

	r.GET("/api/manga", s.handleSearchManga)
	r.GET("/api/manga/:id", s.handleGetManga)

	protected := r.Group("/api")
	protected.Use(s.authMiddleware())
	{
		protected.GET("/library", s.handleListLibrary)
		protected.POST("/library", s.handleAddLibrary)
		protected.PUT("/library/:mangaId/progress", s.handleUpdateProgress)
	}

	r.POST("/api/admin/manga/:id/release", s.adminMiddleware(), s.handleReleaseChapter)
	r.GET("/ws", s.handleWebSocket)

	return r
}

func (s *Server) authMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		hdr := c.GetHeader("Authorization")
		if !strings.HasPrefix(hdr, "Bearer ") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}
		tokenStr := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
		claims, err := auth.ParseToken(s.jwtSecret, tokenStr)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
			return
		}
		c.Set("user_id", claims.UserID)
		c.Set("username", claims.Username)
		c.Set("role", claims.Role)
		c.Next()
	}
}

func (s *Server) adminMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if sec := c.GetHeader("X-Admin-Secret"); sec != "" && sec == s.adminSecret {
			c.Next()
			return
		}
		hdr := c.GetHeader("Authorization")
		if strings.HasPrefix(hdr, "Bearer ") {
			tokenStr := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
			claims, err := auth.ParseToken(s.jwtSecret, tokenStr)
			if err != nil {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid token"})
				return
			}
			if claims.Role != "admin" {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "admin role required"})
				return
			}
			c.Set("user_id", claims.UserID)
			c.Set("username", claims.Username)
			c.Set("role", claims.Role)
			c.Next()
			return
		}
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "admin authentication required"})
	}
}

func (s *Server) handleHealth(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":            "ok",
		"redis_available":   s.cache.Ping(c.Request.Context()),
		"udp_subscribers":   s.udpServer.SubscriberCount(),
		"tcp_listen_addr":   s.tcpHub.Addr(),
		"udp_listen_addr":   s.udpServer.Addr(),
	})
}

type authRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Role     string `json:"role,omitempty"`
}

func (s *Server) handleRegister(c *gin.Context) {
	var req authRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON payload"})
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if len(req.Username) < 3 || len(req.Password) < 4 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "username (>=3 chars) and password (>=4 chars) are required"})
		return
	}
	role := "user"
	if req.Role == "admin" && c.GetHeader("X-Admin-Secret") == s.adminSecret {
		role = "admin"
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	u, err := s.store.CreateUser(c.Request.Context(), req.Username, hash, role)
	if err != nil {
		if errors.Is(err, ErrUserExists) {
			c.JSON(http.StatusConflict, gin.H{"error": "username already exists"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create user"})
		return
	}
	tok, err := auth.GenerateToken(s.jwtSecret, u.ID, u.Username, u.Role, 24*time.Hour)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate token"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"user":  u,
		"token": tok,
	})
}

func (s *Server) handleLogin(c *gin.Context) {
	var req authRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON payload"})
		return
	}
	u, err := s.store.GetUserByUsername(c.Request.Context(), req.Username)
	if err != nil || !auth.CheckPassword(u.PasswordHash, req.Password) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid username or password"})
		return
	}
	tok, err := auth.GenerateToken(s.jwtSecret, u.ID, u.Username, u.Role, 24*time.Hour)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate token"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"user":  u,
		"token": tok,
	})
}

func fromProtoManga(m *catalogpb.Manga) catalog.Manga {
	return catalog.Manga{
		ID:            m.GetId(),
		Title:         m.GetTitle(),
		Author:        m.GetAuthor(),
		Genres:        m.GetGenres(),
		Status:        m.GetStatus(),
		TotalChapters: m.GetTotalChapters(),
		Description:   m.GetDescription(),
	}
}

func writeGRPCError(c *gin.Context, err error) {
	st, ok := status.FromError(err)
	if !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "catalog service unavailable"})
		return
	}
	switch st.Code() {
	case codes.NotFound:
		c.JSON(http.StatusNotFound, gin.H{"error": st.Message()})
	case codes.InvalidArgument:
		c.JSON(http.StatusBadRequest, gin.H{"error": st.Message()})
	case codes.Unavailable, codes.DeadlineExceeded:
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "catalog service unavailable"})
	default:
		c.JSON(http.StatusBadGateway, gin.H{"error": st.Message()})
	}
}

func (s *Server) handleSearchManga(c *gin.Context) {
	q := c.Query("q")
	ctx, cancel := context.WithTimeout(c.Request.Context(), s.grpcTimeout)
	defer cancel()

	resp, err := s.catalog.SearchManga(ctx, &catalogpb.SearchMangaRequest{Query: q})
	if err != nil {
		writeGRPCError(c, err)
		return
	}
	items := make([]catalog.Manga, 0, len(resp.GetItems()))
	for _, m := range resp.GetItems() {
		items = append(items, fromProtoManga(m))
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (s *Server) handleGetManga(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "manga id is required"})
		return
	}

	if cached, hit := s.cache.GetManga(c.Request.Context(), id); hit {
		c.Header("X-Cache", "HIT")
		c.JSON(http.StatusOK, gin.H{"manga": cached})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), s.grpcTimeout)
	defer cancel()

	resp, err := s.catalog.GetManga(ctx, &catalogpb.GetMangaRequest{Id: id})
	if err != nil {
		writeGRPCError(c, err)
		return
	}
	m := fromProtoManga(resp.GetManga())
	s.cache.SetManga(c.Request.Context(), m)
	c.Header("X-Cache", "MISS")
	c.JSON(http.StatusOK, gin.H{"manga": m})
}

func (s *Server) handleListLibrary(c *gin.Context) {
	userID := c.GetInt64("user_id")
	entries, err := s.store.ListLibrary(c.Request.Context(), userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load library"})
		return
	}

	// Best-effort enrichment from catalog gRPC so titles and total_chapters display cleanly.
	for i := range entries {
		ctx, cancel := context.WithTimeout(c.Request.Context(), s.grpcTimeout)
		resp, err := s.catalog.GetManga(ctx, &catalogpb.GetMangaRequest{Id: entries[i].MangaID})
		cancel()
		if err == nil && resp.GetManga() != nil {
			entries[i].Title = resp.GetManga().GetTitle()
			entries[i].TotalChapters = resp.GetManga().GetTotalChapters()
		}
	}
	c.JSON(http.StatusOK, gin.H{"items": entries})
}

type addLibraryRequest struct {
	MangaID string `json:"manga_id"`
	Status  string `json:"status"`
}

func (s *Server) handleAddLibrary(c *gin.Context) {
	var req addLibraryRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.MangaID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "manga_id is required"})
		return
	}
	if req.Status == "" {
		req.Status = "plan-to-read"
	}
	if !IsValidStatus(req.Status) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "status must be plan-to-read, reading, or completed"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), s.grpcTimeout)
	resp, err := s.catalog.GetManga(ctx, &catalogpb.GetMangaRequest{Id: req.MangaID})
	cancel()
	if err != nil {
		writeGRPCError(c, err)
		return
	}

	userID := c.GetInt64("user_id")
	entry, err := s.store.AddToLibrary(c.Request.Context(), userID, req.MangaID, req.Status)
	if err != nil {
		if errors.Is(err, ErrLibraryExists) {
			c.JSON(http.StatusConflict, gin.H{"error": "manga already in your library"})
			return
		}
		if errors.Is(err, ErrInvalidStatus) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to add manga to library"})
		return
	}
	entry.Title = resp.GetManga().GetTitle()
	entry.TotalChapters = resp.GetManga().GetTotalChapters()
	c.JSON(http.StatusCreated, gin.H{"item": entry})
}

type updateProgressRequest struct {
	CurrentChapter int32  `json:"current_chapter"`
	Status         string `json:"status,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
}

func (s *Server) handleUpdateProgress(c *gin.Context) {
	mangaID := strings.TrimSpace(c.Param("mangaId"))
	var req updateProgressRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON payload"})
		return
	}
	if req.CurrentChapter < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "current_chapter must be >= 0"})
		return
	}
	if req.Status != "" && !IsValidStatus(req.Status) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid status"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), s.grpcTimeout)
	resp, err := s.catalog.GetManga(ctx, &catalogpb.GetMangaRequest{Id: mangaID})
	cancel()
	if err != nil {
		writeGRPCError(c, err)
		return
	}
	totalChapters := resp.GetManga().GetTotalChapters()
	if req.CurrentChapter > totalChapters {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "current_chapter exceeds total_chapters",
		})
		return
	}

	userID := c.GetInt64("user_id")
	entry, err := s.store.UpdateProgress(c.Request.Context(), userID, mangaID, req.CurrentChapter, req.Status)
	if err != nil {
		if errors.Is(err, ErrLibraryNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "manga not found in your library"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update progress"})
		return
	}
	entry.Title = resp.GetManga().GetTitle()
	entry.TotalChapters = totalChapters

	// Push TCP event ONLY to other connected sessions of the same user.
	s.tcpHub.PublishProgress(userID, req.SessionID, TCPProgressEvent{
		Type:    "progress_updated",
		MangaID: mangaID,
		Chapter: entry.CurrentChapter,
		Version: entry.Version,
		Status:  entry.Status,
	})

	c.JSON(http.StatusOK, gin.H{"item": entry})
}

type releaseChapterRequest struct {
	TotalChapters int32 `json:"total_chapters"`
}

func (s *Server) handleReleaseChapter(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	var req releaseChapterRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.TotalChapters <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "positive total_chapters is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), s.grpcTimeout)
	resp, err := s.catalog.UpdateChapters(ctx, &catalogpb.UpdateChaptersRequest{
		Id:            id,
		TotalChapters: req.TotalChapters,
	})
	cancel()
	if err != nil {
		writeGRPCError(c, err)
		return
	}

	m := fromProtoManga(resp.GetManga())
	s.cache.InvalidateManga(c.Request.Context(), m.ID)
	notified := s.udpServer.BroadcastNewChapter(m.ID, m.Title, m.TotalChapters)

	c.JSON(http.StatusOK, gin.H{
		"manga":           m,
		"udp_notified":    notified,
		"cache_invalidated": true,
	})
}

func (s *Server) handleWebSocket(c *gin.Context) {
	tokenStr := strings.TrimSpace(c.Query("token"))
	if tokenStr == "" {
		hdr := c.GetHeader("Authorization")
		if strings.HasPrefix(hdr, "Bearer ") {
			tokenStr = strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
		}
	}
	claims, err := auth.ParseToken(s.jwtSecret, tokenStr)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or missing token"})
		return
	}
	room := c.DefaultQuery("room", "general")
	s.wsHub.ServeClient(c.Writer, c.Request, claims.Username, room)
}
