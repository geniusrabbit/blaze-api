// Package repository stores passkeys in the database.
package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/geniusrabbit/blaze-api/repository"
	"github.com/geniusrabbit/blaze-api/repository/passkey"
)

// Repository of passkeys. Reads go to the master: a login follows the
// registration or the start of the ceremony at once.
type Repository struct {
	repository.Repository
}

var _ passkey.Repository = (*Repository)(nil)

// New passkey repository
func New() *Repository {
	return &Repository{}
}

// ListByUser returns the passkeys of the user.
func (r *Repository) ListByUser(ctx context.Context, userID uint64) (list []*passkey.Passkey, err error) {
	err = r.Master(ctx).Where("user_id = ?", userID).Order("id").Find(&list).Error
	return list, err
}

// GetByCredentialID returns nil if there is no such passkey.
func (r *Repository) GetByCredentialID(ctx context.Context, credentialID []byte) (*passkey.Passkey, error) {
	item := new(passkey.Passkey)
	err := r.Master(ctx).First(item, "credential_id = ?", credentialID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

// Create stores a new passkey.
func (r *Repository) Create(ctx context.Context, item *passkey.Passkey) error {
	return r.Master(ctx).Create(item).Error
}

// UpdateUsage stores the credential state and the time after a login.
func (r *Repository) UpdateUsage(ctx context.Context, item *passkey.Passkey) error {
	return r.Master(ctx).Model(&passkey.Passkey{ID: item.ID}).
		Select("credential", "last_used_at").Updates(item).Error
}

// Delete removes the passkey of the user.
func (r *Repository) Delete(ctx context.Context, userID, id uint64) error {
	res := r.Master(ctx).Where("id = ? AND user_id = ?", id, userID).Delete(&passkey.Passkey{})
	if res.Error == nil && res.RowsAffected == 0 {
		return repository.ErrNotFound
	}
	return res.Error
}

// CreateChallenge stores the challenge and removes the expired ones.
func (r *Repository) CreateChallenge(ctx context.Context, challenge *passkey.Challenge) error {
	err := r.Master(ctx).Where("expires_at < ?", challenge.CreatedAt).Delete(&passkey.Challenge{}).Error
	if err != nil {
		return err
	}
	return r.Master(ctx).Create(challenge).Error
}

// TakeChallenge removes the challenge and returns it.
func (r *Repository) TakeChallenge(ctx context.Context, id uuid.UUID, kind string, userID uint64, now time.Time) (*passkey.Challenge, error) {
	item := new(passkey.Challenge)
	err := r.Master(ctx).First(item, "id = ? AND kind = ? AND user_id = ? AND expires_at > ?", id, kind, userID, now).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Of parallel requests only one deletes the row
	res := r.Master(ctx).Delete(&passkey.Challenge{}, "id = ?", id)
	if res.Error != nil || res.RowsAffected == 0 {
		return nil, res.Error
	}
	return item, nil
}
