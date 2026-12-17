package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mangahub/internal/backend"
	"mangahub/internal/config"
	"mangahub/proto/catalogpb"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	cfg := config.Load()

	store, err := backend.NewStore(cfg.BackendDBPath)
	if err != nil {
		log.Fatalf("backend store init failed: %v", err)
	}
	defer store.Close()

	grpcConn, err := grpc.NewClient(cfg.CatalogGRPCTarget, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatalf("gRPC dial setup failed: %v", err)
	}
	defer grpcConn.Close()
	catalogClient := catalogpb.NewCatalogServiceClient(grpcConn)

	cache := backend.NewMangaCache(cfg.RedisEnabled, cfg.RedisAddr, cfg.RedisPassword, cfg.RedisTTLSeconds)
	defer cache.Close()

	tcpHub := backend.NewTCPHub(cfg.JWTSecret)
	go func() {
		if err := tcpHub.ListenAndServe(cfg.TCPAddr); err != nil {
			log.Fatalf("TCP hub failed: %v", err)
		}
	}()
	defer tcpHub.Close()

	udpServer := backend.NewUDPServer(cfg.JWTSecret)
	go func() {
		if err := udpServer.ListenAndServe(cfg.UDPAddr); err != nil {
			log.Fatalf("UDP server failed: %v", err)
		}
	}()
	defer udpServer.Close()

	wsHub := backend.NewWSHub()

	srv := backend.NewServer(
		store,
		catalogClient,
		cache,
		tcpHub,
		udpServer,
		wsHub,
		cfg.JWTSecret,
		cfg.AdminSecret,
		cfg.GRPCTimeout,
	)

	httpSrv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: srv.Router(),
	}

	go func() {
		log.Printf("MangaHub Backend HTTP + WS listening on %s (gRPC target %s)", cfg.HTTPAddr, cfg.CatalogGRPCTarget)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server failed: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Println("Shutting down MangaHub Backend...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}
