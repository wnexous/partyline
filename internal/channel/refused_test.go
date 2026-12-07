package channel

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/api/dto"
)

// PR-01: a platform refusal comes as 422 platform_refused and is a sure failure; an older server's 502
// that says so is one too; a 502 without Partyline's body (a proxy's page) or a 524 may have been sent.
func TestRefusedKnowsWhatWasNotSent(t *testing.T) {
	require.True(t, refused(&statusError{status: http.StatusUnprocessableEntity, code: dto.ErrorCodePlatformRefused,
		msg: "the platform did not take the file: POST /send/media: status 413"}))
	require.True(t, refused(&statusError{status: http.StatusBadGateway, msg: "the platform did not take the file: x"}))
	require.False(t, refused(errors.New("partyline: server answered 502")))
	require.False(t, refused(&statusError{status: 524, msg: "a timeout"}))
}
