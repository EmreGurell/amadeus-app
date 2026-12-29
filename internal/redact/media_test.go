package redact

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"
)

// randomBase64 is the base64 of n noisy bytes.
func randomBase64(seed int64, n int) string {
	raw := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(raw)
	return base64.StdEncoding.EncodeToString(raw)
}

// wrap breaks s every width characters with sep.
func wrap(s string, width int, sep string) string {
	var lines []string
	for len(s) > width {
		lines, s = append(lines, s[:width]), s[width:]
	}
	return strings.Join(append(lines, s), sep)
}

// leftover is a 16-character piece of payload still in out, line breaks and
// escapes aside; "" when there is none.
func leftover(out, payload string) string {
	plain := strings.NewReplacer(`\r`, "", `\n`, "", `\t`, "", `\u002f`, "/", `\u002b`, "+", `\u003d`, "=", `\`, "", "\r", "", "\n", "", "\t", "", " ", "").Replace(out)
	grams := map[string]bool{}
	for i := 0; i+16 <= len(payload); i++ {
		grams[payload[i:i+16]] = true
	}
	for i := 0; i+16 <= len(plain); i++ {
		if grams[plain[i:i+16]] {
			return plain[i : i+16]
		}
	}
	return ""
}

func TestMediaData(t *testing.T) {
	b64 := randomBase64(1, 3000)
	// A length that leaves a short, padded last line.
	odd := randomBase64(2, 2000)
	png := "iVBORw0KGgo" + randomBase64(3, 75)
	escaped := strings.ReplaceAll(b64, "/", `\/`)
	const uri = "data:image/png;base64,"

	type tc struct{ in, payload, want string }
	cases := map[string]tc{
		"data uri":        {`{"error":{"message":"bad image ` + uri + b64 + `"}}`, b64, `{"error":{"message":"bad image ` + MediaMark + `"}}`},
		"json-escaped":    {`{"error":"data:image\/jpeg;base64,` + escaped + `"}`, b64, `{"error":"` + MediaMark + `"}`},
		"unicode escapes": {`"` + uri + strings.NewReplacer("/", `\u002f`, "+", `\u002B`).Replace(b64) + `"`, b64, `"` + MediaMark + `"`},
		"cut short":       {`invalid: data:image/webp;base64,` + b64[:1100], b64, `invalid: ` + MediaMark},
		"params":          {`data:image/png;name=x.png;base64,` + b64, b64, MediaMark},
		"upper case":      {`DATA:IMAGE/PNG;BASE64,` + b64, b64, MediaMark},
		"words after":     {uri + b64 + ` is not valid`, b64, MediaMark + ` is not valid`},
		"words after cut": {uri + b64[:1100] + ` is not valid`, b64, MediaMark + ` is not valid`},
		"line after cut":  {uri + b64[:1100] + "\nplease try again", b64, MediaMark + "\nplease try again"},
		"two uris":        {uri + b64 + ` and ` + uri + odd + `.`, odd, MediaMark + ` and ` + MediaMark + `.`},
		"space split":     {uri + wrap(b64, 76, " ") + `" refused`, b64, MediaMark + `" refused`},
		"head then break": {uri + "\n" + wrap(odd, 76, "\n") + `"}`, odd, MediaMark + `"}`},
		"no prefix":       {`the content "` + b64 + `" is not an image`, b64, `the content "` + MediaMark + `" is not an image`},
		"no prefix, json": {`"` + escaped + `"`, b64, `"` + MediaMark + `"`},
		"signed":          {`bad image ` + png + ` given`, png, `bad image ` + MediaMark + ` given`},
		"signed jpeg":     {`bad "\/9j\/` + b64[:70] + `"`, b64, `bad "` + MediaMark + `"`},
		"signed webp":     {`image=UklGR` + b64[:70], b64, MediaMark},
		"signed gif":      {`R0lGOD` + b64[:70] + `: refused`, b64, MediaMark + `: refused`},
	}
	for name, sep := range map[string]string{
		"lf": "\n", "crlf": "\r\n", "indented": "\r\n    ",
		"escaped lf": `\n`, "escaped crlf": `\r\n`, "twice escaped": `\\n`, "unicode lf": `\u000a`,
	} {
		for _, width := range []int{64, 76} {
			key := name + " " + string(rune('0'+width/10)) + string(rune('0'+width%10))
			for kind, payload := range map[string]string{"long": b64, "padded": odd} {
				cases["uri "+kind+" "+key] = tc{`{"m":"` + uri + wrap(payload, width, sep) + `"}`, payload, `{"m":"` + MediaMark + `"}`}
				cases["bare "+kind+" "+key] = tc{`{"m":"` + wrap(payload, width, sep) + `"}`, payload, `{"m":"` + MediaMark + `"}`}
			}
			// The whole URI wrapped, head included, so the lines are not
			// multiples of four.
			whole := wrap(uri+odd, width, sep)
			cases["uri wrapped whole "+key] = tc{whole + `" bad`, odd, MediaMark + `" bad`}
			cases["uri cut "+key] = tc{`x ` + uri + wrap(b64, width, sep)[:1000], b64, `x ` + MediaMark}
			cases["escaped slash "+key] = tc{`"data:image\/png;base64,` + strings.ReplaceAll(wrap(b64, width, sep), "/", `\/`) + `"`, b64, `"` + MediaMark + `"`}
		}
	}
	// The smallest valid images are far shorter than the other limits.
	tiny := map[string]string{
		"gif":             "R0lGODlhAQABAIAAAP///wAAACwAAAAAAQABAAACAkQBADs=",
		"gif transparent": "R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7",
		"png":             "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
		"webp":            "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==",
		"at the limit":    "R0lGODlhAQABAIAAAP///wAA",
	}
	var pixel bytes.Buffer
	if err := jpeg.Encode(&pixel, image.NewGray(image.Rect(0, 0, 1, 1)), nil); err != nil {
		t.Fatal(err)
	}
	tiny["jpeg"] = base64.StdEncoding.EncodeToString(pixel.Bytes())
	for name, p := range tiny {
		// Real images, as far as the standard library reads them (not WebP).
		if name != "webp" && name != "at the limit" {
			raw, err := base64.StdEncoding.DecodeString(p)
			if err == nil {
				_, _, err = image.Decode(bytes.NewReader(raw))
			}
			if err != nil {
				t.Errorf("sample %s is not an image: %v", name, err)
			}
		}
		cases["tiny field "+name] = tc{`{"source":{"data":"` + p + `"}}`, p, `{"source":{"data":"` + MediaMark + `"}}`}
		cases["tiny alone "+name] = tc{p, p, MediaMark}
		cases["tiny word "+name] = tc{`bad image: ` + p + `, refused`, p, `bad image: ` + MediaMark + `, refused`}
		cases["tiny named "+name] = tc{`image=` + p, p, MediaMark}
		cases["tiny after a break "+name] = tc{`x:\n` + p, p, `x:\n` + MediaMark}
		cases["tiny escaped quotes "+name] = tc{`\"` + strings.ReplaceAll(p, "/", `\/`) + `\"`, p, `\"` + MediaMark + `\"`}
		// Wrapped, the first line still long enough to be recognised.
		for sepName, sep := range map[string]string{"lf": "\n", "crlf": "\r\n", "escaped lf": `\n`, "escaped crlf": `\r\n`} {
			for _, width := range []int{24, 32, 76} {
				cases["tiny wrapped "+name+" "+sepName+" "+strconv.Itoa(width)] = tc{`{"data":"` + wrap(p, width, sep) + `"}`, p, `{"data":"` + MediaMark + `"}`}
			}
		}
	}
	// Whatever a field is called, "_", "-" or "." in its name included.
	for _, f := range []struct{ before, name, after, kept string }{
		{`image_data=`, "gif", ``, `image_`},
		{`image-data=`, "gif", ``, `image-`},
		{`source.data=`, "gif", ``, `source.`},
		{`"image_data":"`, "png", `"`, `"image_data":"`},
		{`b64_json: `, "jpeg", ``, `b64_json: `},
		{`x_data=`, "webp", ``, `x_`},
	} {
		p := tiny[f.name]
		cases["tiny in "+f.before] = tc{f.before + p + f.after, p, f.kept + MediaMark + f.after}
	}
	for name, c := range cases {
		out := MediaData(c.in)
		if left := leftover(out, c.payload); left != "" {
			t.Errorf("%s: base64 left (%q) in %q", name, left, out[:min(len(out), 200)])
		}
		if out != c.want {
			t.Errorf("%s: got %q, want %q", name, out[:min(len(out), 200)], c.want)
		}
	}
}

// Ordinary error text is left alone.
func TestMediaDataKeeps(t *testing.T) {
	hex := strings.Repeat("e3b0c44298fc1c14", 4)
	digest := randomBase64(4, 48) // 64 characters
	model := strings.Repeat("vendor-model.v2-", 19)
	for _, keep := range []string{
		`prompt is too long: 250000 tokens > 200000 maximum`,
		`{"error":{"type":"rate_limit_error","message":"slow down","request_id":"req_011CXYZabcdefghijklmnop"}}`,
		`This model's maximum context length is 128000 tokens. data: none`,
		`see https://example.com/docs/errors/context-length for the limits`,
		`model ` + model + ` not found`,
		`model ` + strings.Repeat("a1B2", 75) + ` not found`,
		`no such file: /srv/` + strings.Repeat("directory/", 150) + `file.txt`,
		`no such file: ` + strings.Repeat("Some1Directory/", 100),
		`GET https://example.com/` + strings.Repeat("segment42/", 140) + `?q=1 failed`,
		`sha1 ` + hex[:40],
		`sha256 ` + hex,
		"digests:\n" + hex + "\n" + hex + "\n" + hex,
		"digests:\n" + digest + "\n" + digest,
		`etag "` + digest + `"`,
		`{"error":{"message":"geçersiz istek","details":["a","b"]},"path":"C:\\new\\temp"}`,
		"Bu model görsel girdisini desteklemiyor.\nLütfen başka bir model seç ve yeniden dene.\n",
		`trailing backslash \`,
		// A signature in a path, in the middle of a name or in too short a run.
		`no such file: /data/9j/file`,
		`no such file: /data/9j/averylongfilename1234567890`,
		`no such file: ./9j/averylongdirectory/file1234`,
		`no such file: ~/9j/averylongdirectory/file1234`,
		`no such file: my_dir-/9j/averylongdirectory/file1234`,
		`GET https://example.com/9j/averylongsegment1234567890 failed`,
		`id abcR0lGODlhAQABAIAAAP///wAA not found`,
		`id req_UklGRabcdefghijklmnopqrstuvwx not found`,
		`model vendor-iVBORw0KGgoabcdefghijklmnop not found`,
		`id foo_R0lGODabcdefghijklmnopqrstuvwx not found`,
		`model my-iVBORw0KGgoabcdefghijklmnop-id not found`,
		`id R0lGOabcdefghijklmnopqrstuvwxyz not found`,
		`id r0lgodabcdefghijklmnopqrstuvwxyz not found`,
		`cut "R0lGODlhAQABAIAAAP///wA" short`,
		`cut "iVBORw0KGgoAAAANSUhEUg" short`,
		`name=aaaaaaaaaaaaaaaaaaaa=UklGRabc`,
		`/9j/4AAQSkZJRg`,
		``,
	} {
		if got := MediaData(keep); got != keep {
			t.Errorf("changed %q to %q", keep, got)
		}
	}
}

// A body is cleaned whole and cut afterwards.
func TestErrorText(t *testing.T) {
	b64 := randomBase64(5, 6000)
	// The image straddles the cut; cut first, 100 characters of it would be
	// too few to recognise.
	head := strings.Repeat("x ", ErrorTextLimit/2-50)
	got := ErrorText("  " + head + b64 + " tail ")
	if want := head + MediaMark + " tail"; got != want {
		t.Errorf("got the end %q", got[len(head):])
	}
	if got := ErrorText(strings.Repeat("ü", ErrorTextLimit)); len(got) > ErrorTextLimit || strings.Trim(got, "ü") != "" {
		t.Errorf("cut to %d bytes", len(got))
	}
}

// No input makes the scan quadratic. 1 MiB is enough for that: a quadratic scan
// of it takes minutes, far past the limit, while the linear one takes seconds
// even under -race on a slow runner (4 MiB took 33 s there).
func TestMediaDataLinear(t *testing.T) {
	start := time.Now()
	for _, unit := range []string{`\`, `\n`, "a ", "a\n", "data:a/b;base64,", strings.Repeat("a", 60) + "\n", strings.Repeat("a", 60) + " x"} {
		MediaData(strings.Repeat(unit, 1<<20/len(unit)))
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("took %s", took)
	}
}
