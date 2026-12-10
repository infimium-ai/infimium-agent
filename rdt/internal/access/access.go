package access

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math"
	"os"
	"slices"
	"time"
)

type Options struct {
	LocalDev    bool
	LicensePath string
	PublicKey   string
	Now         func() int64
}

type Claims struct {
	Audience  string   `json:"audience"`
	Subject   string   `json:"subject"`
	Feature   string   `json:"feature,omitempty"`
	IssuedAt  float64  `json:"issuedAt"`
	ExpiresAt float64  `json:"expiresAt"`
	Features  []string `json:"features"`
}

type Controller struct {
	Mode        string
	localDev    bool
	licensePath string
	publicKey   string
	now         func() int64
}

func CreateAccess(opts Options) *Controller {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixMilli() }
	}
	mode := "licensed"
	if opts.LocalDev {
		mode = "local-development"
	}
	return &Controller{
		Mode:        mode,
		localDev:    opts.LocalDev,
		licensePath: opts.LicensePath,
		publicKey:   opts.PublicKey,
		now:         nowFn,
	}
}

type envelope struct {
	Payload   *string `json:"payload"`
	Signature *string `json:"signature"`
}

func (c *Controller) Require(feature string) (*Claims, error) {
	if c.localDev {
		return &Claims{Subject: "local-developer", Feature: feature}, nil
	}
	if c.licensePath == "" || c.publicKey == "" {
		return nil, errors.New("Subscription required. No verified entitlement is configured.")
	}
	raw, err := os.ReadFile(c.licensePath)
	if err != nil {
		return nil, err
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Payload == nil || env.Signature == nil {
		return nil, errors.New("Invalid entitlement.")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(*env.Payload)
	if err != nil {
		return nil, errors.New("Invalid entitlement.")
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(*env.Signature)
	if err != nil {
		return nil, errors.New("Invalid entitlement signature.")
	}
	pub, err := parseEd25519PublicKey(c.publicKey)
	if err != nil || !ed25519.Verify(pub, payloadBytes, sigBytes) {
		return nil, errors.New("Invalid entitlement signature.")
	}
	var claims Claims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, errors.New("Invalid entitlement.")
	}
	now := float64(c.now())
	if claims.Audience != "infimium-premium" ||
		claims.Subject == "" ||
		math.IsNaN(claims.ExpiresAt) || math.IsInf(claims.ExpiresAt, 0) || claims.ExpiresAt <= now ||
		math.IsNaN(claims.IssuedAt) || math.IsInf(claims.IssuedAt, 0) || claims.IssuedAt > now ||
		claims.ExpiresAt-claims.IssuedAt > 86_400_000 ||
		!slices.Contains(claims.Features, feature) {
		return nil, errors.New("Entitlement expired or feature unavailable.")
	}
	return &claims, nil
}

func parseEd25519PublicKey(pemStr string) (ed25519.PublicKey, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("invalid PEM")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	edPub, ok := pub.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("not an Ed25519 public key")
	}
	return edPub, nil
}
