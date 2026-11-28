package server

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// loginCodeTTL is how long a code of `acron ui` can be used.
const loginCodeTTL = time.Minute

// loginCodes are the codes that log the browser in to the dashboard, each
// good for one use within loginCodeTTL.
type loginCodes struct {
	mu    sync.Mutex
	codes map[string]time.Time // code → when it expires
}

func newLoginCodes() *loginCodes { return &loginCodes{codes: map[string]time.Time{}} }

func (l *loginCodes) issue(now time.Time) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	code := hex.EncodeToString(b)
	l.mu.Lock()
	defer l.mu.Unlock()
	for c, exp := range l.codes {
		if !now.Before(exp) {
			delete(l.codes, c)
		}
	}
	l.codes[code] = now.Add(loginCodeTTL)
	return code, nil
}

func (l *loginCodes) redeem(code string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	exp, ok := l.codes[code]
	if !ok {
		return false
	}
	delete(l.codes, code)
	return now.Before(exp)
}
