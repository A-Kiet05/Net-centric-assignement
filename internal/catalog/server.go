package catalog

import (
	"context"
	"errors"

	"mangahub/proto/catalogpb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Server struct {
	catalogpb.UnimplementedCatalogServiceServer
	store *Store
}

func NewServer(store *Store) *Server {
	return &Server{store: store}
}

func toProto(m Manga) *catalogpb.Manga {
	return &catalogpb.Manga{
		Id:            m.ID,
		Title:         m.Title,
		Author:        m.Author,
		Genres:        m.Genres,
		Status:        m.Status,
		TotalChapters: m.TotalChapters,
		Description:   m.Description,
	}
}

func (s *Server) SearchManga(ctx context.Context, req *catalogpb.SearchMangaRequest) (*catalogpb.SearchMangaResponse, error) {
	items, err := s.store.SearchManga(ctx, req.GetQuery())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "search manga: %v", err)
	}
	pbItems := make([]*catalogpb.Manga, 0, len(items))
	for _, m := range items {
		pbItems = append(pbItems, toProto(m))
	}
	return &catalogpb.SearchMangaResponse{Items: pbItems}, nil
}

func (s *Server) GetManga(ctx context.Context, req *catalogpb.GetMangaRequest) (*catalogpb.MangaResponse, error) {
	m, err := s.store.GetManga(ctx, req.GetId())
	if err != nil {
		if errors.Is(err, ErrInvalidInput) {
			return nil, status.Error(codes.InvalidArgument, "manga id is required")
		}
		if errors.Is(err, ErrNotFound) {
			return nil, status.Errorf(codes.NotFound, "manga %q not found", req.GetId())
		}
		return nil, status.Errorf(codes.Internal, "get manga: %v", err)
	}
	return &catalogpb.MangaResponse{Manga: toProto(m)}, nil
}

func (s *Server) UpdateChapters(ctx context.Context, req *catalogpb.UpdateChaptersRequest) (*catalogpb.MangaResponse, error) {
	if req.GetId() == "" || req.GetTotalChapters() < 0 {
		return nil, status.Error(codes.InvalidArgument, "valid manga id and non-negative total_chapters are required")
	}
	m, err := s.store.UpdateChapters(ctx, req.GetId(), req.GetTotalChapters())
	if err != nil {
		if errors.Is(err, ErrInvalidInput) {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		if errors.Is(err, ErrNotFound) {
			return nil, status.Errorf(codes.NotFound, "manga %q not found", req.GetId())
		}
		return nil, status.Errorf(codes.Internal, "update chapters: %v", err)
	}
	return &catalogpb.MangaResponse{Manga: toProto(m)}, nil
}
