//go:build !cpsintegration

package plugin

import "net/http"

func configureQuotaTrust(*http.Transport) error { return nil }
