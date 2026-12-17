// Copyright (c) 2024 Tulir Asokan
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package utf16chunk

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"
)

type Reader struct {
	r   io.Reader
	buf []byte
	ptr int
}

func NewReader(r io.Reader) *Reader {
	return &Reader{
		r:   r,
		buf: make([]byte, 32*1024),
	}
}

const utf16MaxSinglePair = 0x10000 // matches surrSelf in encoding/utf16/utf16.go

func UTF16Length(utf8Bytes []byte, maxLength int) (length, i int) {
	if maxLength < 0 {
		maxLength = len(utf8Bytes)
	}
	for i < len(utf8Bytes) && length < maxLength {
		r, size := utf8.DecodeRune(utf8Bytes[i:])
		if r >= utf16MaxSinglePair {
			length += 2
		} else {
			length += 1
		}
		i += size
	}
	return
}

const LengthDataDelimiter = '\n'

func (cr *Reader) ReadChunk() ([]byte, error) {
	idx := bytes.IndexByte(cr.buf[:cr.ptr], LengthDataDelimiter)
	for idx == -1 && cr.ptr < 10 {
		n, err := cr.r.Read(cr.buf[cr.ptr:])
		if err != nil {
			return nil, err
		}
		cr.ptr += n
		idx = bytes.IndexByte(cr.buf[:cr.ptr], LengthDataDelimiter)
	}
	if idx == -1 {
		return nil, fmt.Errorf("no newline found in chunk")
	}
	expectedLength, err := strconv.Atoi(string(cr.buf[:idx]))
	if err != nil {
		return nil, fmt.Errorf("failed to parse chunk length: %w", err)
	} else if expectedLength < 0 {
		return nil, fmt.Errorf("invalid chunk length %d", expectedLength)
	}
	cr.ptr = copy(cr.buf, cr.buf[idx+1:cr.ptr])
	var data []byte
	for {
		receivedLength, i := UTF16Length(cr.buf[:cr.ptr], expectedLength)
		data = append(data, cr.buf[:i]...)
		cr.ptr = copy(cr.buf, cr.buf[i:cr.ptr])
		expectedLength -= receivedLength
		if expectedLength <= 0 {
			return data, nil
		}
		n, err := cr.r.Read(cr.buf[cr.ptr:])
		if err != nil {
			return nil, err
		}
		cr.ptr += n
	}
}
