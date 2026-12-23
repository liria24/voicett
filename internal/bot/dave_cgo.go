//go:build cgo && !nodave

package bot

import (
	"log/slog"

	"github.com/disgoorg/godave"
	"github.com/disgoorg/godave/golibdave"
)

func newDaveSessionCreateFunc(_ *slog.Logger) godave.SessionCreateFunc {
	return golibdave.NewSession
}
