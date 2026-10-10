package setup

import (
	"context"
	"errors"
)

// Placeholders until the packaging work lands.

func modelsReady(p Paths) bool { return false }

func downloadModels(ctx context.Context, p Paths, progress Progress) error {
	return errors.New("not implemented")
}

func hammerspoonState(p Paths) HammerspoonState { return HammerspoonState{} }

func installHammerspoon(ctx context.Context, p Paths, progress Progress) error {
	return errors.New("not implemented")
}
