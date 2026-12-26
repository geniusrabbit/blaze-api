// Package repository stores login codes in the database.
package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/geniusrabbit/blaze-api/repository"
	"github.com/geniusrabbit/blaze-api/repository/logincode"
)

// Repository of login codes. Reads go to the master: a replica may lag behind
// the attempts that limit the guessing.
type Repository struct {
	repository.Repository
}

var _ logincode.Repository = (*Repository)(nil)

// New login code repository
func New() *Repository {
	return &Repository{}
}

// Create stores the code and removes the ones created before the time.
func (r *Repository) Create(ctx context.Context, code *logincode.LoginCode, removeBefore time.Time) error {
	if err := r.Master(ctx).Where("created_at < ?", removeBefore).Delete(&logincode.LoginCode{}).Error; err != nil {
		return err
	}
	return r.Master(ctx).Create(code).Error
}

// CountSince returns the number of codes requested for the email.
func (r *Repository) CountSince(ctx context.Context, email string, since time.Time) (count int64, err error) {
	err = r.Master(ctx).Model(&logincode.LoginCode{}).
		Where("email = ? AND created_at > ?", email, since).Count(&count).Error
	return count, err
}

// Attempt atomically takes one attempt of an active code and returns it.
func (r *Repository) Attempt(ctx context.Context, id uuid.UUID, maxAttempts int, now time.Time) (*logincode.LoginCode, error) {
	res := r.Master(ctx).Model(&logincode.LoginCode{}).
		Where("id = ? AND consumed_at IS NULL AND attempts < ? AND expires_at > ?", id, maxAttempts, now).
		UpdateColumn("attempts", gorm.Expr("attempts + 1"))
	if res.Error != nil || res.RowsAffected == 0 {
		return nil, res.Error
	}
	code := new(logincode.LoginCode)
	if err := r.Master(ctx).First(code, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return code, nil
}

// AttemptsSince returns the number of attempts for all codes of the email.
func (r *Repository) AttemptsSince(ctx context.Context, email string, since time.Time) (count int64, err error) {
	err = r.Master(ctx).Model(&logincode.LoginCode{}).
		Where("email = ? AND created_at > ?", email, since).
		Select("COALESCE(SUM(attempts), 0)").Scan(&count).Error
	return count, err
}

// Consume marks the code as used. Returns false if it already was.
func (r *Repository) Consume(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	res := r.Master(ctx).Model(&logincode.LoginCode{}).
		Where("id = ? AND consumed_at IS NULL", id).UpdateColumn("consumed_at", now)
	return res.RowsAffected == 1, res.Error
}
