package ollama

import (
	"errors"
	"net/url"
	"os"
	"strings"
)

func OllamaEndpoint(host ...string) (string, error) {
	raw := ""
	if len(host) > 0 && host[0] != "" {
		raw = host[0]
	} else {
		raw = os.Getenv("OLLAMA_HOST")
	}
	val := strings.TrimSpace(raw)
	if val == "" {
		val = "http://127.0.0.1:11434"
	}
	if !strings.Contains(val, "://") {
		val = "http://" + val
	}
	u, err := url.Parse(val)
	if err != nil {
		return "", errors.New("OLLAMA_HOST must be a local HTTP origin (127.0.0.1, localhost, or ::1). Remote planning is disabled.")
	}
	hostname := u.Hostname()
	if u.Scheme != "http" ||
		(hostname != "127.0.0.1" && hostname != "localhost" && hostname != "::1") ||
		u.User != nil ||
		(u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("OLLAMA_HOST must be a local HTTP origin (127.0.0.1, localhost, or ::1). Remote planning is disabled.")
	}
	return u.Scheme + "://" + u.Host, nil
}

func OllamaURL(path string, host ...string) (string, error) {
	ep, err := OllamaEndpoint(host...)
	if err != nil {
		return "", err
	}
	return ep + path, nil
}
