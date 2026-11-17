package models

type Request struct {
	Login      string `json:"login"`
	Password   string `json:"password"`
	InviteCode string `json:"invite"`
}
