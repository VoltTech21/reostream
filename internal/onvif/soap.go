// Package onvif serves the parts of ONVIF that Frigate's PTZ client uses:
// device, media (profiles, stream URI) and PTZ. It speaks SOAP 1.2 with a
// WS-Security UsernameToken, and leaves the cameras to a Backend.
//
// Written from the ONVIF WSDLs and from what Frigate's client sends
// (docs/design/onvif-ptz.md), not from any other ONVIF server.
package onvif

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Namespaces in replies.
const (
	nsSOAP   = "http://www.w3.org/2003/05/soap-envelope"
	nsDevice = "http://www.onvif.org/ver10/device/wsdl"
	nsMedia  = "http://www.onvif.org/ver10/media/wsdl"
	nsPTZ    = "http://www.onvif.org/ver20/ptz/wsdl"
	nsSchema = "http://www.onvif.org/ver10/schema"
	nsError  = "http://www.onvif.org/ver10/error"
)

// maxRequest bounds a request body; Frigate's are well under 4 KiB.
const maxRequest = 64 << 10

// envelope is one request: its security token, if any, and its operation.
type envelope struct {
	Security *usernameToken
	// Op is the local name of the body's first element, e.g. GetProfiles.
	Op string
	// Inner is that element, whole, for the operation to decode.
	Inner []byte
}

type usernameToken struct {
	Username string `xml:"Username"`
	Password struct {
		Type  string `xml:"Type,attr"`
		Value string `xml:",chardata"`
	} `xml:"Password"`
	Nonce   string `xml:"Nonce"`
	Created string `xml:"Created"`
}

type rawEnvelope struct {
	Header struct {
		Security *struct {
			Token *usernameToken `xml:"UsernameToken"`
		} `xml:"Security"`
	} `xml:"Header"`
	Body struct {
		Inner []byte `xml:",innerxml"`
	} `xml:"Body"`
}

func readEnvelope(r io.Reader) (envelope, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxRequest+1))
	if err != nil {
		return envelope{}, err
	}
	if len(b) > maxRequest {
		return envelope{}, errors.New("onvif: request too large")
	}
	var raw rawEnvelope
	if err := xml.Unmarshal(b, &raw); err != nil {
		return envelope{}, fmt.Errorf("onvif: not a SOAP envelope: %w", err)
	}
	var env envelope
	if s := raw.Header.Security; s != nil {
		env.Security = s.Token
	}
	d := xml.NewDecoder(bytes.NewReader(raw.Body.Inner))
	for {
		start := d.InputOffset()
		tok, err := d.Token()
		if err != nil {
			return envelope{}, errors.New("onvif: empty SOAP body")
		}
		if se, ok := tok.(xml.StartElement); ok {
			env.Op = se.Name.Local
			if err := d.Skip(); err != nil {
				return envelope{}, fmt.Errorf("onvif: bad SOAP body: %w", err)
			}
			env.Inner = raw.Body.Inner[start:d.InputOffset()]
			return env, nil
		}
	}
}

// writeResponse sends body, an XML-marshalable reply element, in a SOAP 1.2
// envelope that declares the namespace prefixes replies use.
func writeResponse(w http.ResponseWriter, body any) {
	inner, err := xml.Marshal(body)
	if err != nil {
		writeFault(w, http.StatusInternalServerError, "env:Receiver", "", err.Error())
		return
	}
	writeEnvelope(w, http.StatusOK, inner)
}

func writeEnvelope(w http.ResponseWriter, status int, inner []byte) {
	w.Header().Set("Content-Type", "application/soap+xml; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>`+
		`<env:Envelope xmlns:env="%s" xmlns:tds="%s" xmlns:trt="%s" xmlns:tptz="%s" xmlns:tt="%s" xmlns:ter="%s">`+
		`<env:Body>`, nsSOAP, nsDevice, nsMedia, nsPTZ, nsSchema, nsError)
	w.Write(inner)
	io.WriteString(w, `</env:Body></env:Envelope>`)
}

// Fault subcodes.
const (
	faultNotAuthorized      = "ter:NotAuthorized"
	faultActionNotSupported = "ter:ActionNotSupported"
	faultInvalidArgVal      = "ter:InvalidArgVal"
	faultNoProfile          = "ter:NoProfile"
	faultNoEntity           = "ter:NoEntity"
)

// writeFault sends a SOAP fault. code is env:Sender or env:Receiver;
// subcode one of the ter: values above, or "".
func writeFault(w http.ResponseWriter, status int, code, subcode, reason string) {
	var b bytes.Buffer
	b.WriteString(`<env:Fault><env:Code><env:Value>` + code + `</env:Value>`)
	if subcode != "" {
		b.WriteString(`<env:Subcode><env:Value>` + subcode + `</env:Value></env:Subcode>`)
	}
	b.WriteString(`</env:Code><env:Reason><env:Text xml:lang="en">`)
	xml.EscapeText(&b, []byte(reason))
	b.WriteString(`</env:Text></env:Reason></env:Fault>`)
	writeEnvelope(w, status, b.Bytes())
}
