package gspro

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
)

// StreamDecoder reads a stream of concatenated JSON values (the Open
// Connect wire format has no framing) and yields each value's raw bytes.
// Malformed input never poisons the stream: on a syntax error the decoder
// discards bytes until the next '{' and resumes, counting what it skipped.
// This matters because the relay's tap may drop teed bytes under
// backpressure, leaving torn JSON in the middle of an otherwise good stream.
type StreamDecoder struct {
	r       io.Reader
	dec     *json.Decoder
	resyncs int
}

func NewStreamDecoder(r io.Reader) *StreamDecoder {
	return &StreamDecoder{r: r, dec: json.NewDecoder(r)}
}

// Resyncs reports how many times the decoder recovered from malformed input.
func (d *StreamDecoder) Resyncs() int { return d.resyncs }

// Next returns the raw bytes of the next complete JSON value.
// io.EOF (or the underlying read error) is returned when the stream ends.
func (d *StreamDecoder) Next() (json.RawMessage, error) {
	for {
		var raw json.RawMessage
		err := d.dec.Decode(&raw)
		if err == nil {
			return raw, nil
		}
		var syn *json.SyntaxError
		var typ *json.UnmarshalTypeError
		if !errors.As(err, &syn) && !errors.As(err, &typ) {
			return nil, err
		}
		d.resyncs++
		if err := d.resync(); err != nil {
			return nil, err
		}
	}
}

// resync rebuilds the decoder over the unconsumed bytes, discarding at
// least one byte and everything up to the next '{' so progress is
// guaranteed even when the bad byte is itself a '{'.
func (d *StreamDecoder) resync() error {
	br := bufio.NewReader(io.MultiReader(d.dec.Buffered(), d.r))
	if _, err := br.ReadByte(); err != nil {
		return err
	}
	for {
		b, err := br.Peek(1)
		if err != nil {
			return err
		}
		if b[0] == '{' {
			break
		}
		if _, err := br.ReadByte(); err != nil {
			return err
		}
	}
	d.r = br
	d.dec = json.NewDecoder(br)
	return nil
}
