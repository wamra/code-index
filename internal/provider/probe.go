package provider

import (
	"context"
	"errors"
	"time"
)

// ProbeTimeout bounds one availability probe of a local Ollama server. A
// refused connection answers at once; this only matters for a server that
// accepts and then stalls.
var ProbeTimeout = 400 * time.Millisecond

// ErrModelMissing: the server answers but does not list the model.
var ErrModelMissing = errors.New("model not available")

type modelMissingError struct{ msg string }

func (e *modelMissingError) Error() string        { return e.msg }
func (e *modelMissingError) Is(target error) bool { return target == ErrModelMissing }

// Probe states.
const (
	ProbeOK        = "ok"
	ProbeNoServer  = "no-server"
	ProbeNoModel   = "no-model"
	ProbeUndecided = "unknown"
	// ProbeRemote: the model would run off this machine; it is never used.
	ProbeRemote = "remote-model"
)

// ProbeOllama asks the Ollama server at base for its model list (GET /api/tags,
// ProbeTimeout) and says whether model is there: ProbeOK, ProbeNoModel when the
// server answers without it, ProbeRemote when it would run off this machine,
// ProbeNoServer for anything else (refused, timeout,
// bad answer). The error says why.
func ProbeOllama(ctx context.Context, base, model string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	err := ollamaHealth(ctx, newHTTP(), trimBase(base), model)
	switch {
	case err == nil:
		return ProbeOK, nil
	case errors.Is(err, ErrRemoteModel):
		return ProbeRemote, err
	case errors.Is(err, ErrModelMissing):
		return ProbeNoModel, err
	}
	return ProbeNoServer, err
}
