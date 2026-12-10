package access

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func makeTestKeyPair(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	return priv, pemStr
}

func writeSignedLicense(t *testing.T, priv ed25519.PrivateKey, claims map[string]any) string {
	t.Helper()
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	sig := ed25519.Sign(priv, payloadBytes)
	env := map[string]string{
		"payload":   base64.RawURLEncoding.EncodeToString(payloadBytes),
		"signature": base64.RawURLEncoding.EncodeToString(sig),
	}
	envBytes, _ := json.Marshal(env)
	p := filepath.Join(t.TempDir(), "entitlement.json")
	if err := os.WriteFile(p, envBytes, 0o600); err != nil {
		t.Fatalf("write license: %v", err)
	}
	return p
}

func TestAccessLocalDevAndSignedEntitlement(t *testing.T) {
	dev := CreateAccess(Options{LocalDev: true})
	if dev.Mode != "local-development" {
		t.Fatalf("expected local-development mode, got %s", dev.Mode)
	}
	if _, err := dev.Require("infimium_map"); err != nil {
		t.Fatalf("local-dev require failed: %v", err)
	}

	priv, pubPEM := makeTestKeyPair(t)
	now := time.Now().UnixMilli()

	// Valid license
	lic := writeSignedLicense(t, priv, map[string]any{
		"subject":   "user@example.com",
		"audience":  "infimium-premium",
		"issuedAt":  now - 1000,
		"expiresAt": now + 3600_000,
		"features":  []string{"infimium_map", "graph_engineering"},
	})
	ctrl := CreateAccess(Options{
		LicensePath: lic,
		PublicKey:   pubPEM,
		Now:         func() int64 { return now },
	})
	if ctrl.Mode != "licensed" {
		t.Fatalf("expected licensed mode, got %s", ctrl.Mode)
	}
	claims, err := ctrl.Require("infimium_map")
	if err != nil {
		t.Fatalf("valid license failed: %v", err)
	}
	if claims.Subject != "user@example.com" {
		t.Fatalf("unexpected subject: %s", claims.Subject)
	}
	if _, err := ctrl.Require("nonexistent_feature"); err == nil {
		t.Fatal("expected missing feature error")
	}

	// Expired license
	expired := writeSignedLicense(t, priv, map[string]any{
		"subject":   "user@example.com",
		"audience":  "infimium-premium",
		"issuedAt":  now - 7200_000,
		"expiresAt": now - 1000,
		"features":  []string{"infimium_map"},
	})
	expCtrl := CreateAccess(Options{
		LicensePath: expired,
		PublicKey:   pubPEM,
		Now:         func() int64 { return now },
	})
	if _, err := expCtrl.Require("infimium_map"); err == nil {
		t.Fatal("expected expired license to fail")
	}

	// Wrong public key (tampered signature)
	_, otherPubPEM := makeTestKeyPair(t)
	badKeyCtrl := CreateAccess(Options{
		LicensePath: lic,
		PublicKey:   otherPubPEM,
		Now:         func() int64 { return now },
	})
	if _, err := badKeyCtrl.Require("infimium_map"); err == nil {
		t.Fatal("expected signature mismatch to fail")
	}
}

func TestAccessRequestsValidationAndIdempotency(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "maps.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	sent := 0
	ar, err := NewAccessRequests(db, "/tmp/demo-project",
		WithEnv(map[string]string{
			"INFIMIUM_SMTP_HOST": "smtp.example.com",
			"INFIMIUM_SMTP_PORT": "587",
			"INFIMIUM_SMTP_USER": "mailer@example.com",
			"INFIMIUM_SMTP_PASS": "secret",
			"INFIMIUM_SMTP_FROM": "noreply@infimium.com",
		}),
		WithMailSender(func(cfg SMTPConfig, msg MailMessage) ([]string, error) {
			sent++
			return []string{msg.To}, nil
		}),
	)
	if err != nil {
		t.Fatalf("NewAccessRequests: %v", err)
	}

	res1, err := ar.Submit(map[string]any{
		"name":       "Aryan Kumar",
		"email":      "aryan@example.com",
		"company":    "Infimium",
		"useCase":    "Evaluating private flagship security orchestration for our team.",
		"requestKey": "11111111-1111-4111-8111-111111111111",
		"consent":    true,
	})
	if err != nil {
		t.Fatalf("Submit 1 failed: %v", err)
	}
	if res1.State != "sent" || sent != 1 {
		t.Fatalf("expected state=sent and sent=1, got %+v sent=%d", res1, sent)
	}

	// Idempotent replay should not resend email
	res2, err := ar.Submit(map[string]any{
		"name":       "Aryan Kumar",
		"email":      "aryan@example.com",
		"company":    "Infimium",
		"useCase":    "Evaluating private flagship security orchestration for our team.",
		"requestKey": "11111111-1111-4111-8111-111111111111",
		"consent":    true,
	})
	if err != nil {
		t.Fatalf("Submit 2 failed: %v", err)
	}
	if res2.ID != res1.ID || sent != 1 {
		t.Fatalf("expected idempotent hit without resending: res1=%v res2=%v sent=%d", res1.ID, res2.ID, sent)
	}

	// Invalid email should fail
	if _, err := ar.Submit(map[string]any{
		"name":       "Aryan",
		"email":      "not-an-email",
		"useCase":    "Need security automation access.",
		"requestKey": "22222222-2222-4222-8222-222222222222",
		"consent":    true,
	}); err == nil {
		t.Fatal("expected invalid email error")
	}
}
