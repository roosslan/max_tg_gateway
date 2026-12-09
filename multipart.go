package main

import (
	"mime"
	"net/textproto"
)

func makeHeader(name, ct string) textproto.MIMEHeader {
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "data", "filename": name}))
	h.Set("Content-Type", ct)
	return h
}
