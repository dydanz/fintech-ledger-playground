package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
)

const (
	maxFullName = 100
	maxBio      = 500
)

type UserService struct {
	users UserStore
}

func NewUserService(users UserStore) *UserService { return &UserService{users: users} }

func (s *UserService) GetProfile(ctx context.Context, userID string) (repository.User, error) {
	return s.users.GetByID(ctx, userID)
}

func (s *UserService) UpdateProfile(ctx context.Context, userID string, p repository.ProfileUpdate) (repository.User, error) {
	const event = "user.profile_update"
	// user_id is on the request's logger (the Auth middleware).
	log := logger.FromContext(ctx)
	refuse := func(msg string) (repository.User, error) {
		log.WarnContext(ctx, "profile update refused", "event", event, "outcome", "denied", "reason", "invalid_input")
		return repository.User{}, &ValidationError{Msg: msg}
	}
	if p.FullName == nil && p.Bio == nil {
		return refuse("at least one of full_name or bio is required")
	}
	if p.FullName != nil {
		name := strings.TrimSpace(*p.FullName)
		if utf8.RuneCountInString(name) > maxFullName {
			return refuse(fmt.Sprintf("full_name must be at most %d characters", maxFullName))
		}
		p.FullName = &name
	}
	if p.Bio != nil && utf8.RuneCountInString(*p.Bio) > maxBio {
		return refuse(fmt.Sprintf("bio must be at most %d characters", maxBio))
	}
	u, err := s.users.UpdateProfile(ctx, userID, p)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		log.WarnContext(ctx, "profile update refused", "event", event, "outcome", "denied", "reason", "not_found")
		return repository.User{}, err
	case err != nil:
		log.ErrorContext(ctx, "profile update failed", "event", event, "outcome", "failure", "reason", "pg_error", "error", err)
		return repository.User{}, err
	}
	log.InfoContext(ctx, "profile updated", "event", event, "outcome", "success")
	return u, nil
}
