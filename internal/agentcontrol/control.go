package agentcontrol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

const (
	EndpointPath = "/v1/endpoint"
	PasswordPath = "/v1/settings-password"
	PairPath     = "/v1/pair"
)

type Endpoint struct {
	Server        string  `json:"server"`
	EnrollmentKey *string `json:"enrollmentKey,omitempty"`
}

type Password struct {
	Password string `json:"password"`
}

type Settings struct {
	URL string `json:"url"`
}

type Pairing struct {
	Code      string `json:"code"`
	Link      string `json:"link"`
	ExpiresAt int64  `json:"expiresAt"`
}

func configID(path string, caseInsensitive bool) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	// Resolve aliases of the state directory, including bind paths using a symlink.
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		path = filepath.Join(dir, filepath.Base(path))
	}
	if caseInsensitive {
		path = strings.ToLower(path)
	}
	sum := sha256.Sum256([]byte(path))
	return fmt.Sprintf("%x", sum[:16]), nil
}

func Serve(ctx context.Context, configPath string, handler http.Handler) (func(), error) {
	listener, err := listen(configPath)
	if err != nil {
		return nil, err
	}
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second,
		WriteTimeout: 40 * time.Second, MaxHeaderBytes: 8 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	server.SetKeepAlivesEnabled(false)
	go server.Serve(listener)
	return func() { _ = server.Close(); _ = listener.Close() }, nil
}

func Call(ctx context.Context, configPath, path string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := dial(ctx, configPath)
		if err != nil {
			return nil, fmt.Errorf("?????? Agent?????? Agent ????????? --config ???: %w", err)
		}
		return conn, nil
	}}
	client := &http.Client{Transport: transport, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://codexrm.local"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode != http.StatusOK {
		var message struct{ Error string }
		if decoder.Decode(&message) == nil && message.Error != "" {
			return errors.New(message.Error)
		}
		return fmt.Errorf("Agent ?? HTTP %d", resp.StatusCode)
	}
	return decoder.Decode(output)
}
