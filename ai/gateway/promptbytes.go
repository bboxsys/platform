package gateway

import "bytes"

// estimateImageTokens is what one picture sent inline in a message counts
// for in an estimate of a call's input: about the most a provider counts
// a picture at once it has scaled it down. Its base64 bytes are not
// counted.
const estimateImageTokens = 1600

// promptBytes is the size a chat or messages body counts for in an
// estimate of its input (estimate): its bytes, but a picture sent inline
// in a message's content counts estimateImageTokens tokens (or its own
// size, when smaller) instead of its base64. A picture is an "image"
// block whose source is {"type":"base64","media_type":"image/...","data":
// ...} on messages, an "image_url" part whose url is a base64 data URL of
// an image on chat; it counts only where the upstream reads it as one:
// in messages[].content[], or in the content of a block there (a tool
// result). The body has already been decoded as JSON once; the scan
// allocates nothing but its stack.
func promptBytes(raw []byte) int64 {
	n := int64(len(raw))
	var sc promptScan
	saved, ok := sc.scan(raw)
	if !ok || saved > n {
		return n
	}
	return n - saved
}

// The keys and type values promptScan tells apart.
const (
	pkOther = iota
	pkMessages
	pkContent
	pkSource
	pkImageURL
	pkType
	pkMediaType
	pkData
	pkURL
)

const (
	ptOther = iota
	ptImage
	ptImageURL
	ptBase64
)

// promptMaxDepth bounds the scan's stack; what is nested deeper is no
// picture where an upstream reads one.
const promptMaxDepth = 64

// promptFrame is an object or an array the scan is in.
type promptFrame struct {
	obj     bool
	key     int // the key the container is the value of, in an object
	wantKey bool
	lastKey int
	typ     int
	image   bool  // media_type is an image's
	data    int64 // the length of "data", a string
	url     int64 // the length of "url", a base64 data URL of an image
	inline  int64 // the length of a picture in "source" or "image_url"
}

type promptScan struct {
	stack []promptFrame
	deep  int
}

// scan returns how many bytes fewer the body counts for.
func (sc *promptScan) scan(raw []byte) (int64, bool) {
	var saved int64
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			end, ok := stringEnd(raw, i+1)
			if !ok {
				return 0, false
			}
			if sc.deep == 0 && len(sc.stack) > 0 {
				sc.str(raw[i+1 : end])
			}
			i = end
		case '{', '[':
			if sc.deep > 0 || len(sc.stack) == promptMaxDepth {
				sc.deep++
				continue
			}
			f := promptFrame{obj: raw[i] == '{', wantKey: raw[i] == '{'}
			if n := len(sc.stack); n > 0 && sc.stack[n-1].obj {
				f.key = sc.stack[n-1].lastKey
			}
			sc.stack = append(sc.stack, f)
		case '}', ']':
			if sc.deep > 0 {
				sc.deep--
				continue
			}
			n := len(sc.stack)
			if n == 0 {
				return 0, false
			}
			f := sc.stack[n-1]
			sc.stack = sc.stack[:n-1]
			if f.obj {
				saved += sc.close(f)
			}
		case ':':
			if sc.deep == 0 && len(sc.stack) > 0 {
				sc.stack[len(sc.stack)-1].wantKey = false
			}
		case ',':
			if sc.deep == 0 && len(sc.stack) > 0 {
				top := &sc.stack[len(sc.stack)-1]
				top.wantKey = top.obj
			}
		}
	}
	return saved, len(sc.stack) == 0 && sc.deep == 0
}

// str takes a string: a key or a value of the innermost container.
func (sc *promptScan) str(s []byte) {
	top := &sc.stack[len(sc.stack)-1]
	if !top.obj {
		return
	}
	if top.wantKey {
		top.lastKey = promptKey(s)
		return
	}
	switch top.lastKey {
	case pkType:
		switch string(s) {
		case "image":
			top.typ = ptImage
		case "image_url":
			top.typ = ptImageURL
		case "base64":
			top.typ = ptBase64
		default:
			top.typ = ptOther
		}
	case pkMediaType:
		top.image = bytes.HasPrefix(s, []byte("image/"))
	case pkData:
		top.data = int64(len(s))
	case pkURL:
		top.url = 0
		if bytes.HasPrefix(s, []byte("data:image/")) {
			if i := bytes.Index(s, []byte(";base64,")); i >= 0 && i < 128 {
				top.url = int64(len(s))
			}
		}
	}
}

// close takes an object that ended and returns the bytes saved by it.
func (sc *promptScan) close(f promptFrame) int64 {
	n := len(sc.stack)
	switch f.key {
	case pkSource:
		if n > 0 && f.typ == ptBase64 && f.image {
			sc.stack[n-1].inline = f.data
		}
		return 0
	case pkImageURL:
		if n > 0 {
			sc.stack[n-1].inline = f.url
		}
		return 0
	}
	if f.inline == 0 || (f.typ != ptImage && f.typ != ptImageURL) || !sc.inContent() {
		return 0
	}
	return f.inline - min(f.inline, estimateImageTokens*estimateBytesPerToken)
}

// inContent reports whether the stack is messages[].content[] of the
// body, or the content of a block there.
func (sc *promptScan) inContent() bool {
	st := sc.stack
	at := func(p []promptFrame) bool {
		return len(p) == 4 && p[0].obj && !p[1].obj && p[1].key == pkMessages &&
			p[2].obj && !p[3].obj && p[3].key == pkContent
	}
	switch len(st) {
	case 4:
		return at(st)
	case 6:
		return at(st[:4]) && st[4].obj && !st[5].obj && st[5].key == pkContent
	}
	return false
}

// promptKey is the key promptScan knows s as.
func promptKey(s []byte) int {
	switch string(s) {
	case "messages":
		return pkMessages
	case "content":
		return pkContent
	case "source":
		return pkSource
	case "image_url":
		return pkImageURL
	case "type":
		return pkType
	case "media_type":
		return pkMediaType
	case "data":
		return pkData
	case "url":
		return pkURL
	}
	return pkOther
}

// stringEnd is the index of the quote that ends a JSON string whose text
// starts at from.
func stringEnd(raw []byte, from int) (int, bool) {
	for {
		q := bytes.IndexByte(raw[from:], '"')
		if q < 0 {
			return 0, false
		}
		end := from + q
		bs := 0
		for k := end - 1; k >= 0 && raw[k] == '\\'; k-- {
			bs++
		}
		if bs%2 == 0 {
			return end, true
		}
		from = end + 1
	}
}
