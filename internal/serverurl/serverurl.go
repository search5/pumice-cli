// Package serverurl turns what a person types as a server address into the HTTP base URL and
// the WebSocket URL the Pumice server serves.
package serverurl

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

type Endpoints struct {
	HTTP string // e.g. https://host:8080, no trailing slash
	WS   string // e.g. wss://host:8080/ws
}

func Parse(input string) (Endpoints, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return Endpoints{}, errors.New("서버 주소가 비어 있습니다")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return Endpoints{}, fmt.Errorf("서버 주소를 해석할 수 없습니다: %w", err)
	}
	if u.Host == "" {
		return Endpoints{}, fmt.Errorf("서버 주소에 호스트가 없습니다: %q", input)
	}
	wsScheme := ""
	switch u.Scheme {
	case "https":
		wsScheme = "wss"
	case "http":
		wsScheme = "ws"
	default:
		return Endpoints{}, fmt.Errorf("지원하지 않는 주소 형식입니다(http 또는 https만 가능): %q", input)
	}
	base := u.Scheme + "://" + u.Host + strings.TrimRight(u.Path, "/")
	return Endpoints{HTTP: base, WS: wsScheme + "://" + u.Host + strings.TrimRight(u.Path, "/") + "/ws"}, nil
}
