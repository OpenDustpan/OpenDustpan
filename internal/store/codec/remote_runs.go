package codec

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ErrRemoteRunRow reports a row of a remote run or of a configuration version
// that the store cannot read: a row of another version of the schema, or a
// damaged row. A caller fails closed.
var ErrRemoteRunRow = errors.New("remote run row is not readable")

// ConfigVersionRow holds the columns of one configuration version.
type ConfigVersionRow struct {
	ID                string
	WorkspaceID       string
	CreatedBy         string
	CreatedAtMs       int64
	Speculative       bool
	State             string
	UploadDigest      []byte
	UploadExpiresAtMs int64
	UploadedAtMs      int64
	BodySha256        []byte
	FileSet           string
	Reason            string
}

// RemoteRunRow holds the columns of one remote run.
type RemoteRunRow struct {
	ID                     string
	WorkspaceID            string
	ConfigurationVersionID string
	CreatedBy              string
	CreatedAtMs            int64
	Message                string
	EndState               string
	Reason                 string
	EndedAtMs              int64
}

// ConfigVersionFromRow reads a configuration version. A row whose state does
// not agree with its other columns is ErrRemoteRunRow.
func ConfigVersionFromRow(r ConfigVersionRow) (remoterun.ConfigVersion, error) {
	upload, uploadErr := sha256Of(r.UploadDigest)
	if uploadErr != nil {
		return remoterun.ConfigVersion{}, uploadErr
	}

	var body [sha256.Size]byte

	if len(r.BodySha256) != 0 {
		var err error

		if body, err = sha256Of(r.BodySha256); err != nil {
			return remoterun.ConfigVersion{}, err
		}
	}

	if !configStateAgrees(&r) {
		return remoterun.ConfigVersion{}, fmt.Errorf("%w: the state of the configuration version", ErrRemoteRunRow)
	}

	return remoterun.ConfigVersion{
		CreatedAt:       FromMillis(r.CreatedAtMs),
		UploadExpiresAt: FromMillis(r.UploadExpiresAtMs),
		UploadedAt:      optionalTime(r.UploadedAtMs),
		Upload:          upload,
		Body:            body,
		ID:              remoterun.ConfigVersionID(r.ID),
		Workspace:       workspace.ID(r.WorkspaceID),
		CreatedBy:       r.CreatedBy,
		Status:          remoterun.ConfigStatus(r.State),
		FileSet:         r.FileSet,
		Reason:          r.Reason,
		Speculative:     r.Speculative,
	}, nil
}

// sha256Of reads a stored hash. A short one would read as a hash with zero
// bytes at its end.
func sha256Of(stored []byte) ([sha256.Size]byte, error) {
	if len(stored) != sha256.Size {
		return [sha256.Size]byte{}, fmt.Errorf("%w: a hash has %d bytes", ErrRemoteRunRow, len(stored))
	}

	return [sha256.Size]byte(stored), nil
}

// configStateAgrees reports whether the state is known and agrees with the
// columns of the upload.
func configStateAgrees(r *ConfigVersionRow) bool {
	body, set, reason := len(r.BodySha256) != 0, r.FileSet != "", r.Reason != ""

	switch remoterun.ConfigStatus(r.State) {
	case remoterun.ConfigPending:
		return !body && !set && !reason
	case remoterun.ConfigUploaded:
		return body && set && !reason
	case remoterun.ConfigErrored:
		return body && !set && reason
	default:
		return false
	}
}

// RemoteRunFromRow reads a remote run. A row with an unknown end, or with an
// end that does not agree with its reason and its time, is ErrRemoteRunRow.
func RemoteRunFromRow(r RemoteRunRow) (remoterun.Run, error) {
	end := remoterun.EndState(r.EndState)
	ended := end == remoterun.Errored || end == remoterun.Canceled

	if (!ended && end != remoterun.NotEnded) || ended != (r.Reason != "") || ended != (r.EndedAtMs != 0) {
		return remoterun.Run{}, fmt.Errorf("%w: the end of the run", ErrRemoteRunRow)
	}

	return remoterun.Run{
		CreatedAt: FromMillis(r.CreatedAtMs),
		EndedAt:   optionalTime(r.EndedAtMs),
		ID:        remoterun.ID(r.ID),
		Workspace: workspace.ID(r.WorkspaceID),
		Config:    remoterun.ConfigVersionID(r.ConfigurationVersionID),
		CreatedBy: r.CreatedBy,
		Message:   r.Message,
		End:       end,
		Reason:    r.Reason,
	}, nil
}

// optionalTime returns the time of ms, or the zero time for 0.
func optionalTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}

	return FromMillis(ms)
}
