package backup

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// splitSQL reads a dump and calls emit once per statement, including its
// terminating ';', holding only that statement in memory. The slice passed to
// emit is reused after emit returns.
//
// It understands the syntax Dump writes and no more: '...' strings (with ”
// doubling), E'...' strings (with backslash escapes), "..." identifiers and
// "--" comments. It does not understand dollar quoting or block comments,
// which Dump never emits. Input that ends inside a statement is an error.
func splitSQL(r io.Reader, emit func(stmt []byte) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var stmt bytes.Buffer
	var quote byte // the open quote character, or 0
	var escapes bool

	// next consumes the following byte if it is want.
	next := func(want byte) (bool, error) {
		b, err := br.Peek(1)
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if b[0] != want {
			return false, nil
		}
		_, err = br.Discard(1)
		return true, err
	}

	for {
		c, err := br.ReadByte()
		// Only a bare io.EOF is the end of the input; a wrapped one is a
		// broken read.
		if err == io.EOF { //nolint:errorlint // see above
			break
		}
		if err != nil {
			return err
		}

		if quote != 0 {
			stmt.WriteByte(c)
			switch {
			case c == '\\' && escapes:
				e, err := br.ReadByte()
				if err != nil {
					return unterminated(err)
				}
				stmt.WriteByte(e)
			case c == quote:
				doubled, err := next(quote)
				if err != nil {
					return err
				}
				if doubled {
					stmt.WriteByte(quote)
				} else {
					quote = 0
				}
			}
			continue
		}

		switch c {
		case '-':
			comment, err := next('-')
			if err != nil {
				return err
			}
			if comment {
				for c != '\n' {
					if c, err = br.ReadByte(); err != nil {
						if err == io.EOF { //nolint:errorlint // as above
							break
						}
						return err
					}
				}
				continue
			}
		case '\'', '"':
			quote = c
			escapes = c == '\'' && isEscapeStringPrefix(stmt.Bytes())
		case ' ', '\t', '\r', '\n':
			if stmt.Len() == 0 {
				continue
			}
		}
		stmt.WriteByte(c)
		if c == ';' {
			if err := emit(stmt.Bytes()); err != nil {
				return err
			}
			stmt.Reset()
		}
	}
	if stmt.Len() != 0 {
		return unterminated(io.ErrUnexpectedEOF)
	}
	return nil
}

func unterminated(cause error) error {
	return errors.Join(errors.New("backup: dump ends inside a statement"), cause)
}

// isEscapeStringPrefix reports whether the text before a quote ends in a
// standalone E, which makes the string an E'...' escape string.
func isEscapeStringPrefix(before []byte) bool {
	n := len(before)
	if n == 0 || (before[n-1] != 'E' && before[n-1] != 'e') {
		return false
	}
	if n == 1 {
		return true
	}
	p := before[n-2]
	isWord := p == '_' || p >= '0' && p <= '9' || p >= 'a' && p <= 'z' || p >= 'A' && p <= 'Z'
	return !isWord
}
