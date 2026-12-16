package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

// Read the original descriptor, never a replacement path. Do not forward
// decoder errors: they may contain arbitrary tool output.
func readProfile(f *os.File, execution time.Duration) ([]build.Span, error) {
	const limit = 1 << 20
	data, err := io.ReadAll(io.NewSectionReader(f, 0, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	if len(data) > limit {
		return nil, errors.New("profile too large")
	}
	var spans []build.Span
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spans); err != nil {
		return nil, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("trailing profile data")
	}
	_, err = build.Analyze(spans, execution)
	return spans, err
}
