package access

import (
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

type AccessRequestInput struct {
	RequestKey string `json:"requestKey"`
	Name       string `json:"name"`
	Email      string `json:"email"`
	Company    string `json:"company"`
	UseCase    string `json:"useCase"`
	Consent    bool   `json:"consent"`
}

type AccessRequestResult struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Message string `json:"message"`
}

type MailMessage struct {
	From    string
	To      string
	ReplyTo string
	Subject string
	Text    string
}

type MailSender func(cfg SMTPConfig, msg MailMessage) ([]string, error)

type SMTPConfig struct {
	Host     string
	Port     int
	Secure   bool
	User     string
	Password string
}

type AccessRequests struct {
	db      *sql.DB
	project string
	env     map[string]string
	send    MailSender
}

type AccessRequestsOption func(*AccessRequests)

func WithEnv(env map[string]string) AccessRequestsOption {
	return func(a *AccessRequests) { a.env = env }
}

func WithMailSender(fn MailSender) AccessRequestsOption {
	return func(a *AccessRequests) { a.send = fn }
}

func NewAccessRequests(db *sql.DB, project string, opts ...AccessRequestsOption) (*AccessRequests, error) {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS premium_access_requests(id TEXT PRIMARY KEY,project TEXT NOT NULL,request_key TEXT NOT NULL,request_hash TEXT NOT NULL,created_at INTEGER NOT NULL,details TEXT NOT NULL,state TEXT NOT NULL,UNIQUE(project,request_key))`)
	if err != nil {
		return nil, err
	}
	ar := &AccessRequests{
		db:      db,
		project: project,
		send:    defaultSendMail,
	}
	for _, opt := range opts {
		opt(ar)
	}
	return ar, nil
}

func (a *AccessRequests) getenv(key string) string {
	if a.env != nil {
		return a.env[key]
	}
	return os.Getenv(key)
}

func validateAccessRequest(raw map[string]any) (AccessRequestInput, error) {
	allowed := map[string]bool{"requestKey": true, "name": true, "email": true, "company": true, "useCase": true, "consent": true}
	for k := range raw {
		if !allowed[k] {
			return AccessRequestInput{}, fmt.Errorf("Unrecognized key in access request: %s", k)
		}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return AccessRequestInput{}, err
	}
	var in AccessRequestInput
	if err := json.Unmarshal(b, &in); err != nil {
		return AccessRequestInput{}, err
	}
	if _, err := uuid.Parse(in.RequestKey); err != nil {
		return AccessRequestInput{}, errors.New("Valid requestKey UUID is required.")
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Email = strings.TrimSpace(in.Email)
	in.Company = strings.TrimSpace(in.Company)
	in.UseCase = strings.TrimSpace(in.UseCase)
	if len(in.Name) < 2 || len(in.Name) > 100 {
		return AccessRequestInput{}, errors.New("Name must be 2-100 characters.")
	}
	if len(in.Email) == 0 || len(in.Email) > 254 {
		return AccessRequestInput{}, errors.New("Valid email is required.")
	}
	addr, err := mail.ParseAddress(in.Email)
	if err != nil || addr.Address != in.Email || !strings.Contains(in.Email, ".") {
		return AccessRequestInput{}, errors.New("Valid email is required.")
	}
	if len(in.Company) > 150 {
		return AccessRequestInput{}, errors.New("Company must be at most 150 characters.")
	}
	if len(in.UseCase) < 10 || len(in.UseCase) > 3000 {
		return AccessRequestInput{}, errors.New("Use case must be 10-3000 characters.")
	}
	if !in.Consent {
		return AccessRequestInput{}, errors.New("Explicit consent is required.")
	}
	return in, nil
}

func (a *AccessRequests) Submit(raw map[string]any) (*AccessRequestResult, error) {
	data, err := validateAccessRequest(raw)
	if err != nil {
		return nil, err
	}
	dataBytes, _ := json.Marshal(data)
	hash := util.SHA256Hex(dataBytes)

	var priorID, priorHash, priorState string
	err = a.db.QueryRow(`SELECT id,request_hash,state FROM premium_access_requests WHERE project=? AND request_key=?`, a.project, data.RequestKey).Scan(&priorID, &priorHash, &priorState)
	if err == nil {
		if priorHash != hash {
			return nil, errors.New("Request key already used for different details.")
		}
		return a.result(priorID, priorState), nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	var count int
	if err := a.db.QueryRow(`SELECT count(*) AS n FROM premium_access_requests WHERE project=? AND created_at>?`, a.project, time.Now().UnixMilli()-3600000).Scan(&count); err != nil {
		return nil, err
	}
	if count >= 10 {
		return nil, errors.New("Access-request limit reached. Please try again later.")
	}

	id := uuid.NewString()
	if _, err := a.db.Exec(`INSERT INTO premium_access_requests VALUES(?,?,?,?,?,?,?)`, id, a.project, data.RequestKey, hash, time.Now().UnixMilli(), string(dataBytes), "saved-not-sent"); err != nil {
		return nil, err
	}

	host := a.getenv("INFIMIUM_SMTP_HOST")
	from := a.getenv("INFIMIUM_SMTP_FROM")
	if host == "" || from == "" {
		return a.result(id, "saved-not-sent"), nil
	}

	port := 465
	if p := a.getenv("INFIMIUM_SMTP_PORT"); p != "" {
		parsed, err := strconv.Atoi(p)
		if err != nil {
			_, _ = a.db.Exec(`UPDATE premium_access_requests SET state=? WHERE id=?`, "delivery-failed", id)
			return a.result(id, "delivery-failed"), nil
		}
		port = parsed
	}
	if port != 465 && port != 587 {
		_, _ = a.db.Exec(`UPDATE premium_access_requests SET state=? WHERE id=?`, "delivery-failed", id)
		return a.result(id, "delivery-failed"), nil
	}

	company := data.Company
	if company == "" {
		company = "Not provided"
	}
	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Secure:   port == 465,
		User:     a.getenv("INFIMIUM_SMTP_USER"),
		Password: a.getenv("INFIMIUM_SMTP_PASSWORD"),
	}
	msg := MailMessage{
		From:    from,
		To:      "aryan@infimium.com",
		ReplyTo: data.Email,
		Subject: "Infimium software change layer access request",
		Text:    fmt.Sprintf("Name: %s\nEmail: %s\nCompany: %s\n\nUse case:\n%s\n\nConsent: explicit submission\nRequest: %s", data.Name, data.Email, company, data.UseCase, id),
	}
	accepted, err := a.send(cfg, msg)
	ok := false
	if err == nil {
		for _, addr := range accepted {
			if strings.ToLower(addr) == "aryan@infimium.com" {
				ok = true
				break
			}
		}
	}
	if err != nil || !ok {
		_, _ = a.db.Exec(`UPDATE premium_access_requests SET state=? WHERE id=?`, "delivery-failed", id)
		return a.result(id, "delivery-failed"), nil
	}
	_, _ = a.db.Exec(`UPDATE premium_access_requests SET state=? WHERE id=?`, "sent", id)
	return a.result(id, "sent"), nil
}

func (a *AccessRequests) result(id, state string) *AccessRequestResult {
	msg := "Saved locally. Email is not configured; this request has not been sent. Contact team@infimium.com."
	switch state {
	case "sent":
		msg = "Request accepted by the mail server for aryan@infimium.com."
	case "delivery-failed":
		msg = "Saved locally, but email delivery failed. Contact team@infimium.com."
	}
	return &AccessRequestResult{ID: id, State: state, Message: msg}
}

func defaultSendMail(cfg SMTPConfig, msg MailMessage) ([]string, error) {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var client *smtp.Client
	var err error
	if cfg.Secure {
		conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12})
		if err != nil {
			return nil, err
		}
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
		client, err = smtp.NewClient(conn, cfg.Host)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
	} else {
		conn, err := dialer.Dial("tcp", addr)
		if err != nil {
			return nil, err
		}
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
		client, err = smtp.NewClient(conn, cfg.Host)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		if err := client.StartTLS(&tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
			_ = client.Close()
			return nil, err
		}
	}
	defer client.Close()
	if cfg.User != "" {
		if err := client.Auth(smtp.PlainAuth("", cfg.User, cfg.Password, cfg.Host)); err != nil {
			return nil, err
		}
	}
	if err := client.Mail(msg.From); err != nil {
		return nil, err
	}
	if err := client.Rcpt(msg.To); err != nil {
		return nil, err
	}
	w, err := client.Data()
	if err != nil {
		return nil, err
	}
	body := fmt.Sprintf("From: %s\r\nTo: %s\r\nReply-To: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", msg.From, msg.To, msg.ReplyTo, msg.Subject, msg.Text)
	if _, err := w.Write([]byte(body)); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	_ = client.Quit()
	return []string{msg.To}, nil
}
