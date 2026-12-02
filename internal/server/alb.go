package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ikawaha/acron/internal/config"
)

// albHeader is the header in which a load balancer of AWS (ALB) with OIDC
// authentication tells who the person is: a JWT it signs with ES256.
const albHeader = "X-Amzn-Oidc-Data"

// albVerifier checks the JWTs of one ALB: their signature, by the public
// key of the region that the key ID names, that the ALB of signer signed
// them, and that they did not expire.
type albVerifier struct {
	signer string
	keyURL func(kid string) string // where the public key of kid is
	client *http.Client
	now    func() time.Time

	mu   sync.Mutex
	keys map[string]*ecdsa.PublicKey
}

func newALBVerifier(region, signer string) *albVerifier {
	return &albVerifier{
		signer: signer,
		keyURL: func(kid string) string {
			return "https://public-keys.auth.elb." + region + ".amazonaws.com/" + kid
		},
		client: &http.Client{Timeout: 10 * time.Second},
		now:    time.Now,
		keys:   map[string]*ecdsa.PublicKey{},
	}
}

// kidForm is the form of a key ID: it goes into the URL of the key.
var kidForm = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)

// decodeSegment decodes a part of a JWT: base64url, with or without the
// padding, which the ALB adds where JWTs leave it out.
func decodeSegment(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// verify checks token and gives the e-mail address of the person.
func (v *albVerifier) verify(ctx context.Context, token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("not a JWT")
	}
	hb, err := decodeSegment(parts[0])
	if err != nil {
		return "", fmt.Errorf("the header of the JWT: %w", err)
	}
	var head struct {
		Alg    string `json:"alg"`
		Kid    string `json:"kid"`
		Signer string `json:"signer"`
		Exp    int64  `json:"exp"`
	}
	if err := json.Unmarshal(hb, &head); err != nil {
		return "", fmt.Errorf("the header of the JWT: %w", err)
	}
	if head.Alg != "ES256" {
		return "", fmt.Errorf("the JWT is signed with %q, not ES256", head.Alg)
	}
	if head.Signer != v.signer {
		return "", fmt.Errorf("the JWT is signed by %q, not the load balancer of server.alb.signer", head.Signer)
	}
	if !kidForm.MatchString(head.Kid) {
		return "", fmt.Errorf("the key ID %q of the JWT is not one", head.Kid)
	}
	sig, err := decodeSegment(parts[2])
	if err != nil || len(sig) != 64 {
		return "", errors.New("the signature of the JWT is not one of ES256")
	}
	key, err := v.key(ctx, head.Kid)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(key, sum[:], r, s) {
		return "", errors.New("the signature of the JWT does not match")
	}
	pb, err := decodeSegment(parts[1])
	if err != nil {
		return "", fmt.Errorf("the claims of the JWT: %w", err)
	}
	var claims struct {
		Email string `json:"email"`
		// EmailVerified is a boolean of OIDC; some providers give it as a
		// string. Absent, the provider does not tell.
		EmailVerified json.RawMessage `json:"email_verified"`
		Exp           int64           `json:"exp"`
	}
	if err := json.Unmarshal(pb, &claims); err != nil {
		return "", fmt.Errorf("the claims of the JWT: %w", err)
	}
	now := v.now().Unix()
	for _, exp := range []int64{head.Exp, claims.Exp} {
		if exp != 0 && now >= exp {
			return "", errors.New("the JWT expired")
		}
	}
	if head.Exp == 0 && claims.Exp == 0 {
		return "", errors.New("the JWT tells no expiry")
	}
	if claims.Email == "" {
		return "", errors.New("the JWT tells no e-mail address (give the scope email to the OIDC of the load balancer)")
	}
	// An address the provider did not verify may be anyone's: the roles go
	// by the address (and *@domain), so it is refused.
	if v := strings.Trim(strings.TrimSpace(string(claims.EmailVerified)), `"`); v != "" && v != "true" {
		return "", fmt.Errorf("the provider did not verify the e-mail address %s (email_verified %s)", claims.Email, claims.EmailVerified)
	}
	email, ok := config.LowerEmail(claims.Email)
	if !ok {
		return "", fmt.Errorf("the e-mail address %q is not of ASCII characters", claims.Email)
	}
	return email, nil
}

// key is the public key of kid, fetched once.
func (v *albVerifier) key(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	v.mu.Lock()
	k, ok := v.keys[kid]
	v.mu.Unlock()
	if ok {
		return k, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.keyURL(kid), nil)
	if err != nil {
		return nil, err
	}
	res, err := v.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch the public key of the load balancer: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch the public key of the load balancer: %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 16<<10))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("the public key of the load balancer is not PEM")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("the public key of the load balancer: %w", err)
	}
	k, ok = pub.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("the public key of the load balancer is not ECDSA")
	}
	v.mu.Lock()
	v.keys[kid] = k
	v.mu.Unlock()
	return k, nil
}
