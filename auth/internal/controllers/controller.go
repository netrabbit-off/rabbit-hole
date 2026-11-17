package controllers

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi"
	"github.com/google/uuid"
	"github.com/netrabbit-off/rabbit-hole/internal/repository"
	"github.com/netrabbit-off/rabbit-hole/pkg/helpers"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
	"github.com/netrabbit-off/rabbit-hole/pkg/utils"
)

type Controller struct {
	userRepo  *repository.UserRepository
	tokenRepo *repository.TokenRepository
}

func GetController(userRepo *repository.UserRepository, tokenRepo *repository.TokenRepository) *Controller {
	return &Controller{userRepo: userRepo, tokenRepo: tokenRepo}
}

func (c *Controller) RegisterHandler(w http.ResponseWriter, r *http.Request) {
	user := &models.User{}
	req := &models.Request{}
	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}
	user.Login = req.Login
	user.Password = req.Password

	if req.InviteCode != "123" {
		res, _ := json.Marshal(&models.Response{
			Error:   "invalid_invite",
			Message: "Неправильный инвайт-код",
		})
		w.WriteHeader(http.StatusForbidden)
		w.Write(res)
		return
	}
	if c.userRepo.Exist(user.Login) {
		res, _ := json.Marshal(&models.Response{
			Error:   "login_taken",
			Message: "Такой логин уже занят",
		})
		w.WriteHeader(http.StatusConflict)
		w.Write(res)
		return
	}

	id := uuid.NewString()
	c.userRepo.CreateUser(id, user.Login, user.Password)

	accessToken, err := helpers.GenToken()
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}

	refreshToken, err := helpers.GenToken()
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}

	if err := c.tokenRepo.CreateToken(r.Context(), accessToken, id, false); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}
	if err := c.tokenRepo.CreateToken(r.Context(), refreshToken, id, true); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}

	res, _ := json.Marshal(&models.Response{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		Message:      id,
		Error:        "false",
	})

	w.WriteHeader(http.StatusOK)
	w.Write([]byte(res))
}

func (c *Controller) LoginHandler(w http.ResponseWriter, r *http.Request) {
	user := &models.User{}
	if err := json.NewDecoder(r.Body).Decode(user); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}

	userID := c.userRepo.CheckLogin(user.Login, user.Password)
	if userID == "" {
		res, _ := json.Marshal(&models.Response{
			Error:   "invalid_credentials",
			Message: "Неправильный логин или пароль",
		})
		w.WriteHeader(http.StatusUnauthorized)
		w.Write(res)
		return
	}
	user.ID = userID

	accessToken, err := helpers.GenToken()
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}

	refreshToken, err := helpers.GenToken()
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}

	if err := c.tokenRepo.CreateToken(r.Context(), accessToken, user.ID, false); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}
	if err := c.tokenRepo.CreateToken(r.Context(), refreshToken, user.ID, true); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
		return
	}

	res, _ := json.Marshal(&models.Response{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		Message:      userID,
		Error:        "false",
	})
	w.WriteHeader(http.StatusOK)
	w.Write(res)
}

func (c *Controller) CheckAuthHandler(w http.ResponseWriter, r *http.Request) {
	token, err := utils.GetToken(r)
	if err != nil {
		res, _ := json.Marshal(&models.Response{
			Error: "UNAUTHORIZED",
		})
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(res))
		return
	}
	println("token: " + token)

	userID, err := c.tokenRepo.CheckToken(r.Context(), token)
	if err != nil {
		res, _ := json.Marshal(&models.Response{
			Error: "UNAUTHORIZED",
		})
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(res))
		return
	}

	res, err := json.Marshal(&models.Response{
		Message: userID,
	})
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(res))
}

func (c *Controller) UpdateTokensHandler(w http.ResponseWriter, r *http.Request) {
	req := &models.Response{}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		res, _ := json.Marshal(&models.Response{
			Error: "UNAUTHORIZED",
		})
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(res))
		return
	}

	access, refresh, err := c.tokenRepo.RefreshTokens(r.Context(), req.RefreshToken)
	if err != nil {
		res, _ := json.Marshal(&models.Response{
			Error: "UNAUTHORIZED",
		})
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(res))
		return
	}

	res, _ := json.Marshal(&models.Response{
		AccessToken:  access,
		RefreshToken: refresh,
	})
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(res))
}

func (c *Controller) GetUserHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	user, err := c.userRepo.GetUserByID(id)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("Error"))
		return
	}

	res, _ := json.Marshal(user)
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(res))
}

func (c *Controller) GetMeHandler(w http.ResponseWriter, r *http.Request) {
	token, err := utils.GetToken(r)
	if err != nil {
		res, _ := json.Marshal(&models.Response{
			Error: "UNAUTHORIZED",
		})
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(res))
		return
	}
	userID, err := c.tokenRepo.CheckToken(r.Context(), token)
	if err != nil {
		res, _ := json.Marshal(&models.Response{
			Error: "UNAUTHORIZED",
		})
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(res))
		return
	}
	user, err := c.userRepo.GetUserByID(userID)
	if err != nil {
		res, _ := json.Marshal(&models.Response{
			Error: "user not found",
		})
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(res))
		return
	}

	res, _ := json.Marshal(user)
	w.WriteHeader(http.StatusOK)
	w.Write(res)
}
