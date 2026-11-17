package repository

import (
	"errors"
	"maps"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

type UserRepository struct {
	DB map[string]*models.User
}

func GetUserRepository(DB map[string]*models.User) *UserRepository {
	return &UserRepository{DB: DB}
}

func (r *UserRepository) CreateUser(id string, login string, password string) error {
	r.DB[id] = &models.User{
		ID:       id,
		Login:    login,
		Password: password,
	}
	return nil
}

func (r *UserRepository) Exist(login string) bool {
	for i := range maps.Keys(r.DB) {
		if r.DB[i].Login == login {
			return true
		}
	}
	return false
}

func (r *UserRepository) CheckLogin(login string, password string) string {
	for i := range maps.Keys(r.DB) {
		if r.DB[i].Login == login && r.DB[i].Password == password {
			return i
		}
	}
	return ""
}

func (r *UserRepository) GetUserByID(id string) (*models.User, error) {
	user, ex := r.DB[id]
	if !ex {
		return nil, errors.New("user not found")
	}
	return user, nil
}
