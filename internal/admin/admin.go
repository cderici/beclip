// Package admin implements the "beclip admin" commands. They run in their
// own process and work on the database directly.
package admin

import (
	"context"
	"fmt"
	"io"
	"time"
)

// EnrollmentCreator makes one-time enrollment tokens.
type EnrollmentCreator interface {
	CreateEnrollment(ctx context.Context, name, ip string) (string, time.Time, error)
}

// Enroll creates a one-time link that registers a passkey and prints it.
// link turns a token into the page URL.
func Enroll(ctx context.Context, c EnrollmentCreator, link func(token string) string, name string, out io.Writer) error {
	token, expires, err := c.CreateEnrollment(ctx, name, "local")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Open this link on the device to register (one use, valid until %s):\n%s\n",
		expires.UTC().Format(time.RFC3339), link(token))
	return err
}
