// Package grpcserver - реализация authv1.AuthServiceServer поверх service.Service:
// перевод запросов gRPC в вызовы сервиса и ошибок сервиса в коды gRPC.
package grpcserver

import (
	"context"
	"errors"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/service"
)

type Server struct {
	authv1.UnimplementedAuthServiceServer
	svc service.Service
}

var _ authv1.AuthServiceServer = (*Server)(nil)

func New(svc service.Service) *Server {
	return &Server{svc: svc}
}

func (s *Server) Register(ctx context.Context, req *authv1.RegisterRequest) (*authv1.RegisterResponse, error) {
	u, err := s.svc.Register(ctx, req.GetEmail(), req.GetPassword())
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.RegisterResponse{UserId: u.ID, Email: u.Email}, nil
}

func (s *Server) Login(ctx context.Context, req *authv1.LoginRequest) (*authv1.LoginResponse, error) {
	tok, err := s.svc.Login(ctx, req.GetEmail(), req.GetPassword())
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.LoginResponse{AccessToken: tok.AccessToken, TokenType: tok.TokenType, ExpiresIn: tok.ExpiresIn}, nil
}

func (s *Server) ValidateToken(ctx context.Context, req *authv1.ValidateTokenRequest) (*authv1.ValidateTokenResponse, error) {
	claims, err := s.svc.ValidateToken(ctx, req.GetToken())
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.ValidateTokenResponse{UserId: claims.UserID, Email: claims.Email}, nil
}

// toStatus переводит ошибку сервиса в статус gRPC. Текст ошибок валидации уходит клиенту как есть,
// прочие ошибки логируются, а клиент получает только "internal error".
func toStatus(err error) error {
	var ve *domain.ValidationError
	switch {
	case errors.As(err, &ve):
		return status.Error(codes.InvalidArgument, ve.Message)
	case errors.Is(err, domain.ErrUserExists):
		return status.Error(codes.AlreadyExists, domain.ErrUserExists.Error())
	case errors.Is(err, domain.ErrInvalidCredentials):
		return status.Error(codes.Unauthenticated, domain.ErrInvalidCredentials.Error())
	case errors.Is(err, domain.ErrInvalidToken):
		return status.Error(codes.Unauthenticated, domain.ErrInvalidToken.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, context.Canceled.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, context.DeadlineExceeded.Error())
	default:
		log.Printf("auth: internal error: %v", err)
		return status.Error(codes.Internal, "internal error")
	}
}
