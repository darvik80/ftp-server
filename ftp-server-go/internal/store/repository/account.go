package repository

import (
	"context"
	"errors"
	"fmt"
	"ftp-server-go/internal/store"
	"time"

	"gorm.io/gorm"
)

type Account struct {
	ID       uint   `gorm:"primaryKey" json:"id"`
	Username string `gorm:"unique" json:"username"`
	Password string `json:"password"`
	Email    string `json:"email"`
	Phone    string `json:"phone"`
	Role     string `json:"role"`
	// Home — каталог внутри корня filesystem, пустое значение означает общий
	// корень. CanWrite по умолчанию истинна: существующие строки при добавлении
	// колонки получают именно default, и false превратил бы миграцию в потерю
	// доступа у всех учётных записей сразу.
	Home      string         `json:"home"`
	CanWrite  bool           `gorm:"default:true" json:"can_write"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at"`
}

type AccountRepository struct{ db *gorm.DB }

func NewAccountRepository(db *gorm.DB) *AccountRepository { return &AccountRepository{db: db} }

func (r *AccountRepository) FindAccount(ctx context.Context, username string) (*Account, error) {
	var account Account
	if err := r.db.WithContext(ctx).First(&account, "username = ?", username).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, store.ErrRecordNotFound
		}

		return nil, fmt.Errorf("find account: %w", err)
	}
	return &account, nil
}

func (r *AccountRepository) Exists(ctx context.Context, username string) (bool, error) {
	var account Account
	if err := r.db.WithContext(ctx).First(&account, "username = ?", username).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("check account existence: %w", err)
	}
	return true, nil
}

func (r *AccountRepository) CreateAccount(ctx context.Context, username, password, home string) error {
	account := &Account{Username: username, Password: password, Home: home}
	// CanWrite не заполняется: пустое значение плюс default:true дают запись с
	// разрешённой записью, как у newly created учётки по умолчанию.
	if err := r.db.WithContext(ctx).Create(account).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return store.ErrRecordAlreadyExists
		}
		return fmt.Errorf("create account: %w", err)
	}

	return nil
}

func AutoMigrate(ctx context.Context, db *gorm.DB) error {
	return db.WithContext(ctx).AutoMigrate(&Account{})
}
