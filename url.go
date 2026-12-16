package main

import (
	"errors"
	"net/url"
)

// validateExternalURL 只允许用系统浏览器打开 http/https/mailto，拒绝 file/javascript 等。
func validateExternalURL(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty url")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http", "https":
		if u.Host == "" {
			return "", errors.New("missing host")
		}
		return raw, nil
	case "mailto":
		if u.Opaque == "" {
			return "", errors.New("empty mail address")
		}
		return raw, nil
	default:
		return "", errors.New("unsupported scheme")
	}
}
