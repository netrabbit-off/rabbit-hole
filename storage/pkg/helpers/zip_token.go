package helpers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"time"
)

// SignZipToken — HMAC-SHA256(folderId|expires, secret), hex.
func SignZipToken(folderId string, expires int64) string {
	secret := []byte(os.Getenv("ZIP_TOKEN_SECRET"))
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "%s|%d", folderId, expires)
	return hex.EncodeToString(mac.Sum(nil))
}

// ValidateZipToken — проверяет подпись и срок.
func ValidateZipToken(folderId, token, expiresStr string) bool {
	expires, err := strconv.ParseInt(expiresStr, 10, 64)
	if err != nil {
		return false
	}
	if time.Now().Unix() > expires {
		return false
	}
	expected := SignZipToken(folderId, expires)
	return hmac.Equal([]byte(expected), []byte(token))
}
