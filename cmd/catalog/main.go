package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mangahub/internal/catalog"
	"mangahub/internal/config"
	"mangahub/proto/catalogpb"

	"google.golang.org/grpc"
)

func main() {
	cfg := config.Load()

	store, err := catalog.NewStore(cfg.CatalogDBPath)
	if err != nil {
		log.Fatalf("catalog store init failed: %v", err)
	}
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	seeded, err := store.SeedIfEmpty(ctx, cfg.SeedFilePath)
	cancel()
	if err != nil {
		log.Fatalf("catalog seed failed: %v", err)
	}
	if seeded > 0 {
		log.Printf("Seeded %d manga records into %s", seeded, cfg.CatalogDBPath)
	} else {
		log.Printf("Catalog database %s already populated", cfg.CatalogDBPath)
	}

	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("failed to listen on %s: %v", cfg.GRPCAddr, err)
	}

	grpcServer := grpc.NewServer()
	catalogpb.RegisterCatalogServiceServer(grpcServer, catalog.NewServer(store))

	go func() {
		log.Printf("Manga Catalog gRPC Service listening on %s", cfg.GRPCAddr)
		if err := grpcServer.Serve(lis); err != nil {
			log.Fatalf("gRPC serve error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Println("Shutting down Manga Catalog gRPC Service...")
	grpcServer.GracefulStop()
}
