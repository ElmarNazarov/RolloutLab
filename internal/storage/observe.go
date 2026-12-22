package storage

import (
	"context"
	"errors"
	"io"
)

// ObserveCAS wraps c so every read that fails its digest check (ErrCorrupt) is reported to
// onCorrupt with the operation name, for the artifact-corruption metric and alert (§13). A nil
// onCorrupt returns c unchanged.
func ObserveCAS(c CAS, onCorrupt func(op string)) CAS {
	if onCorrupt == nil {
		return c
	}
	return &observedCAS{CAS: c, onCorrupt: onCorrupt}
}

type observedCAS struct {
	CAS
	onCorrupt func(op string)
}

func (o *observedCAS) Get(ctx context.Context, d string) (io.ReadCloser, error) {
	rc, err := o.CAS.Get(ctx, d)
	if err != nil {
		if errors.Is(err, ErrCorrupt) {
			o.onCorrupt("get")
		}
		return nil, err
	}
	return &observedReader{ReadCloser: rc, o: o}, nil
}

type observedReader struct {
	io.ReadCloser
	o        *observedCAS
	reported bool
}

func (r *observedReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil && !r.reported && errors.Is(err, ErrCorrupt) {
		r.reported = true
		r.o.onCorrupt("get")
	}
	return n, err
}
