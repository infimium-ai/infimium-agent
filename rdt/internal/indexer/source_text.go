package indexer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const SourceTextVersion = "bom-aware-strict-text-v1"

type DecodedSource struct {
	Text     string
	Encoding string
}

// DecodeSourceText strictly decodes UTF-8, UTF-16LE, or UTF-16BE source bytes with BOM detection.
func DecodeSourceText(raw []byte) (DecodedSource, error) {
	if len(raw) >= 4 && ((raw[0] == 0xff && raw[1] == 0xfe && raw[2] == 0x00 && raw[3] == 0x00) ||
		(raw[0] == 0x00 && raw[1] == 0x00 && raw[2] == 0xfe && raw[3] == 0xff)) {
		return DecodedSource{}, errors.New("Unsupported UTF-32 source encoding.")
	}
	encoding := "utf-8"
	if len(raw) >= 2 && raw[0] == 0xff && raw[1] == 0xfe {
		encoding = "utf-16le"
	} else if len(raw) >= 2 && raw[0] == 0xfe && raw[1] == 0xff {
		encoding = "utf-16be"
	}

	var text string
	switch encoding {
	case "utf-8":
		if !utf8.Valid(raw) {
			return DecodedSource{}, errors.New("Invalid utf-8 source bytes; no lossy source was captured.")
		}
		// TextDecoder('utf-8') strips leading UTF-8 BOM (EF BB BF)
		trimmed := bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
		text = string(trimmed)
	case "utf-16le", "utf-16be":
		body := raw[2:]
		if len(body)%2 != 0 {
			return DecodedSource{}, errors.New("Invalid " + encoding + " source bytes; no lossy source was captured.")
		}
		units := make([]uint16, len(body)/2)
		for i := 0; i < len(units); i++ {
			if encoding == "utf-16le" {
				units[i] = binary.LittleEndian.Uint16(body[i*2 : i*2+2])
			} else {
				units[i] = binary.BigEndian.Uint16(body[i*2 : i*2+2])
			}
		}
		// Strict surrogate pair validation (fatal: true)
		var sb strings.Builder
		for i := 0; i < len(units); i++ {
			u := units[i]
			if u >= 0xD800 && u <= 0xDBFF {
				if i+1 >= len(units) || units[i+1] < 0xDC00 || units[i+1] > 0xDFFF {
					return DecodedSource{}, errors.New("Invalid " + encoding + " source bytes; no lossy source was captured.")
				}
				r := utf16.DecodeRune(rune(u), rune(units[i+1]))
				sb.WriteRune(r)
				i++
			} else if u >= 0xDC00 && u <= 0xDFFF {
				return DecodedSource{}, errors.New("Invalid " + encoding + " source bytes; no lossy source was captured.")
			} else {
				sb.WriteRune(rune(u))
			}
		}
		text = sb.String()
	}

	if strings.ContainsRune(text, '\x00') {
		return DecodedSource{}, errors.New("Binary or unsupported source encoding contains null characters.")
	}
	return DecodedSource{Text: text, Encoding: encoding}, nil
}
