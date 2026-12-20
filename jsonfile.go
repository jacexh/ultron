package ultron

import (
	"context"
	"os"
	"path/filepath"
)

// JSONFileOutput is a built-in Output that writes the final Report to a file
// as a versioned JSON document (see EncodeReport). The file is replaced as a
// whole, so it never holds a partial Report.
type JSONFileOutput struct {
	NopOutput
	path string
}

// NewJSONFileOutput returns an Output that writes the final Report to path.
func NewJSONFileOutput(path string) *JSONFileOutput {
	return &JSONFileOutput{path: path}
}

// OnRunEnd writes r.
func (o *JSONFileOutput) OnRunEnd(_ context.Context, r *Report) error {
	f, err := os.CreateTemp(filepath.Dir(o.path), "."+filepath.Base(o.path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	// CreateTemp makes the file private; a report is for everyone to read.
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := EncodeReport(f, r); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), o.path)
}
