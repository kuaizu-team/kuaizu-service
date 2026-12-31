package cmd

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/labstack/echo/v4"
	echomiddleware "github.com/labstack/echo/v4/middleware"
)

var scheduleSharePath = regexp.MustCompile(`(/schedule-social/(?:view|copy)/)[^/?#]+`)

func logRequestURI(uri string) string {
	uri = scheduleSharePath.ReplaceAllString(uri, "${1}[redacted]")
	path, raw, ok := strings.Cut(uri, "?")
	if !ok {
		return uri
	}
	decoded, _ := url.PathUnescape(path)
	if !strings.HasSuffix(strings.TrimSuffix(decoded, "/"), "/users/me/schedules") {
		return uri
	}
	query, err := url.ParseQuery(raw)
	if err != nil {
		return path + "?[redacted]"
	}
	if !query.Has("keyword") {
		return uri
	}
	query.Set("keyword", "REDACTED")
	return path + "?" + query.Encode()
}

func NewRequestLogger() echo.MiddlewareFunc {
	return echomiddleware.RequestLoggerWithConfig(echomiddleware.RequestLoggerConfig{
		LogStatus:   true,
		LogURI:      true,
		LogError:    true,
		LogMethod:   true,
		LogLatency:  true,
		HandleError: true,
		LogValuesFunc: func(c echo.Context, v echomiddleware.RequestLoggerValues) error {
			// Color codes
			const (
				reset   = "\033[0m"
				gray    = "\033[90m"
				cyan    = "\033[36m"
				blue    = "\033[34m"
				green   = "\033[32m"
				yellow  = "\033[33m"
				red     = "\033[31m"
				magenta = "\033[35m"
			)

			// Skip health checks
			if v.URI == "/health" {
				return nil
			}

			v.URI = logRequestURI(v.URI)

			// Method color
			methodColor := cyan
			switch v.Method {
			case "GET":
				methodColor = blue
			case "POST":
				methodColor = green
			case "PUT":
				methodColor = yellow
			case "DELETE":
				methodColor = red
			case "PATCH":
				methodColor = magenta
			}

			// Status color
			statusColor := green
			if v.Status >= 500 {
				statusColor = red
			} else if v.Status >= 400 {
				statusColor = yellow
			} else if v.Status >= 300 {
				statusColor = cyan
			}

			// Format: timestamp method uri status latency
			fmt.Printf("%s%s%s %s%s%s %s %s%d%s %s%v%s\n",
				gray, v.StartTime.Format("2006/01/02 15:04:05"), reset,
				methodColor, v.Method, reset,
				v.URI,
				statusColor, v.Status, reset,
				gray, v.Latency, reset,
			)

			// Print detailed error information for error responses
			if v.Status >= 400 {
				// Print request details
				fmt.Printf("%s[ERROR DETAILS]%s\n", red, reset)
				fmt.Printf("  %sRequest:%s %s %s\n", yellow, reset, v.Method, v.URI)

				// Print request headers (excluding sensitive ones)
				if c.Request() != nil {
					fmt.Printf("  %sHeaders:%s\n", yellow, reset)
					for key, values := range c.Request().Header {
						// Skip sensitive headers
						if key == "Authorization" || key == "Cookie" {
							fmt.Printf("    %s: %s[REDACTED]%s\n", key, gray, reset)
							continue
						}
						for _, value := range values {
							fmt.Printf("    %s: %s\n", key, value)
						}
					}
				}

				// Print user info if available
				if userID := c.Get("userID"); userID != nil {
					fmt.Printf("  %sUser ID:%s %v\n", yellow, reset, userID)
				}
				if openID := c.Get("openID"); openID != nil {
					fmt.Printf("  %sOpen ID:%s %v\n", yellow, reset, openID)
				}

				// Print error from multiple sources
				// 1. Error from RequestLoggerValues
				if v.Error != nil {
					fmt.Printf("  %sError:%s %v\n", red, reset, v.Error)
				}

				// 2. Error stored in context by handler/middleware
				if handlerErr := c.Get("handlerError"); handlerErr != nil {
					fmt.Printf("  %sHandler Error:%s %v\n", red, reset, handlerErr)
				}

				// 3. For 500 errors, also check response body if available
				if v.Status >= 500 && v.Error == nil && c.Get("handlerError") == nil {
					fmt.Printf("  %sNote:%s Internal server error occurred but error details not captured\n", yellow, reset)
				}
			}

			return nil
		},
	})
}
