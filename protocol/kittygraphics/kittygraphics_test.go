package kittygraphics

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"strconv"
	"testing"

	"bnema.dev/vev-vt/graphics"
)

func apc(header, payload string) []byte {
	return append([]byte("\x1b_G"+header+";"+payload+"\x1b\\"), []byte{}...)
}

func pngBytes(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	img.SetRGBA(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestParserRecognizesSplitPrefixAndPreservesText(t *testing.T) {
	p := NewParser()
	var events []Event
	for _, b := range []byte("before\x1b_Ga=q,i=7;\x1b\\after") {
		events = append(events, p.Feed([]byte{b})...)
	}
	var textBefore, textAfter []byte
	var command Event
	for _, event := range events {
		if event.Kind == EventText && command.Kind == 0 {
			textBefore = append(textBefore, event.Text...)
		}
		if event.Kind == EventCommand {
			command = event
		}
		if event.Kind == EventText && command.Kind != 0 {
			textAfter = append(textAfter, event.Text...)
		}
	}
	if string(textBefore) != "before" || command.Kind != EventCommand || string(textAfter) != "after" {
		t.Fatalf("events = %#v", events)
	}
	if command.Command.Controls.Action != ActionQuery || command.Command.Controls.ImageID != 7 {
		t.Fatalf("command = %#v", command.Command)
	}
}

func TestSessionCapabilityQueryValidatesWithoutPersisting(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)

	result, err := session.Feed(apc("a=q,i=31,t=d,f=24,s=1,v=1", "AAAA"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(result.Bytes()); got != "\x1b_Gi=31;OK\x1b\\" {
		t.Fatalf("response = %q", got)
	}
	if got := scene.Usage(); got != (graphics.Usage{}) {
		t.Fatalf("query persisted graphics state: %#v", got)
	}
}

func TestSessionAcceptsKittenZlibCompressedRGB(t *testing.T) {
	raw := []byte{
		255, 0, 0, 0, 255, 0,
		0, 0, 255, 255, 255, 255,
	}
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	payload := base64.RawStdEncoding.EncodeToString(compressed.Bytes())
	split := len(payload) / 2
	split -= split % 4
	first, err := session.Feed(apc("a=T,q=2,f=24,o=z,m=1,s=2,v=2", payload[:split]))
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Mutations) != 0 {
		t.Fatalf("first chunk mutations = %#v", first.Mutations)
	}
	result, err := session.Feed(apc("m=0", payload[split:]))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Mutations) != 1 || result.Mutations[0].Kind != MutationPlacement {
		t.Fatalf("mutations = %#v", result.Mutations)
	}
	assets := scene.Snapshot().Assets()
	if len(assets) != 1 || assets[0].Format() != graphics.AssetFormatRGB || !bytes.Equal(assets[0].Encoded(), raw) {
		t.Fatalf("assets = %#v", assets)
	}
}

func TestSessionAcceptsZlibCompressedCapabilityQuery(t *testing.T) {
	raw := []byte{1, 2, 3}
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	_, _ = zw.Write(raw)
	_ = zw.Close()

	session := NewSession(graphics.NewScene(graphics.Limits{}))
	payload := base64.RawStdEncoding.EncodeToString(compressed.Bytes())
	result, err := session.Feed(apc("a=q,i=31,f=24,o=z,s=1,v=1", payload))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(result.Bytes()); got != "\x1b_Gi=31;OK\x1b\\" {
		t.Fatalf("response = %q", got)
	}
}

func TestSessionBoundsZlibDecompression(t *testing.T) {
	raw := bytes.Repeat([]byte{1}, 64)
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	_, _ = zw.Write(raw)
	_ = zw.Close()

	session := NewSession(graphics.NewScene(graphics.Limits{}), Limits{MaxDecodedBytes: 32})
	payload := base64.RawStdEncoding.EncodeToString(compressed.Bytes())
	_, err := session.Feed(apc("a=T,f=24,o=z,s=1,v=1", payload))
	if !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("error = %v, want ErrPayloadTooLarge", err)
	}
}

func TestSessionUsesCurrentKittenChunkFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/kitten-icat-stream-chunk.bin")
	if err != nil {
		t.Fatal(err)
	}
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	// Feed split boundaries deliberately unrelated to APC boundaries. This
	// models the short writes observed from the current kitten/icat fixture.
	rng := rand.New(rand.NewSource(7))
	var result Result
	for len(data) != 0 {
		n := 1 + rng.Intn(4096)
		if n > len(data) {
			n = len(data)
		}
		part, err := session.Feed(data[:n])
		if err != nil {
			t.Fatal(err)
		}
		result.Events = append(result.Events, part.Events...)
		result.Responses = append(result.Responses, part.Responses...)
		result.Mutations = append(result.Mutations, part.Mutations...)
		data = data[n:]
	}
	if len(result.Mutations) != 1 || result.Mutations[0].Kind != MutationPlacement {
		t.Fatalf("mutations = %#v", result.Mutations)
	}
	if got := scene.Usage(); got.Assets != 1 || got.Placements != 1 || got.DecodedPixels != 40000 {
		t.Fatalf("usage = %#v", got)
	}
	if len(result.Responses) != 0 {
		t.Fatalf("quiet fixture response = %q", result.Bytes())
	}
	if _, ok := session.Image(0); ok {
		t.Fatal("unidentified fixture image was retained as a reusable mapping")
	}
}

func TestDecodeBase64AcceptsStandardAndRaw(t *testing.T) {
	want := []byte{0, 1, 2, 253, 254, 255}
	standard := base64.StdEncoding.EncodeToString(want)
	raw := base64.RawStdEncoding.EncodeToString(want)
	for _, encoded := range []string{standard, raw} {
		got, err := DecodeBase64([]byte(encoded))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("DecodeBase64(%q) = %x, %v", encoded, got, err)
		}
	}
	if _, err := DecodeBase64([]byte("not+base64?")); !errors.Is(err, ErrInvalidBase64) {
		t.Fatalf("invalid base64 error = %v", err)
	}
}

func TestSessionAcceptsRawBase64AndMapsPlacement(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	payload := base64.RawStdEncoding.EncodeToString([]byte{1, 2, 3, 4})
	result, err := session.Feed(apc("a=t,i=9,f=32,s=1,v=1,q=2", payload))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Responses) != 0 || len(result.Mutations) != 1 {
		t.Fatalf("result = %#v", result)
	}
	asset, ok := session.Image(9)
	if !ok {
		t.Fatal("image mapping missing")
	}
	if _, err := session.Feed(apc("a=p,i=9,p=4,X=5,Y=6,c=1,r=1", "")); err != nil {
		t.Fatal(err)
	}
	placement, ok := session.Placement(9, 4)
	if !ok {
		t.Fatal("placement mapping missing")
	}
	view, ok := scene.Snapshot().Placement(placement)
	if !ok || view.AssetID() != asset || view.Destination() != (graphics.PixelRect{X: 5, Y: 6, Width: 1, Height: 1}) {
		t.Fatalf("placement = %#v, ok=%v", view, ok)
	}
}

func TestPlacementIDsAreScopedToTheirImage(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	payload := base64.RawStdEncoding.EncodeToString([]byte{1, 2, 3, 4})
	for _, imageID := range []uint64{1, 2} {
		if _, err := session.Feed(apc("a=t,i="+strconv.FormatUint(imageID, 10)+",f=32,s=1,v=1,q=2", payload)); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Feed(apc("a=p,i="+strconv.FormatUint(imageID, 10)+",p=7,q=2", "")); err != nil {
			t.Fatal(err)
		}
	}
	first, ok := session.Placement(1, 7)
	if !ok {
		t.Fatal("first placement missing")
	}
	second, ok := session.Placement(2, 7)
	if !ok || first == second {
		t.Fatalf("placement mapping collision: first=%v second=%v ok=%v", first, second, ok)
	}
	if got := scene.Usage().Placements; got != 2 {
		t.Fatalf("placements = %d, want 2", got)
	}
}

func TestParseAPCAcceptsPayloadFreeCommands(t *testing.T) {
	for _, raw := range []string{"\x1b_Ga=d,d=a\x1b\\", "\x1b_Ga=p,i=1\x1b\\"} {
		command, err := ParseAPC([]byte(raw))
		if err != nil {
			t.Fatalf("ParseAPC(%q) error = %v", raw, err)
		}
		if len(command.Payload) != 0 {
			t.Fatalf("ParseAPC(%q) payload = %q", raw, command.Payload)
		}
	}
}

func TestMalformedTruncatedInterleavedAndOversizeAreBounded(t *testing.T) {
	if _, err := ParseCommand([]byte("a=q,a=t;")); !errors.Is(err, ErrDuplicateControl) {
		t.Fatalf("duplicate control error = %v", err)
	}
	if _, err := ParseCommand([]byte("a=q,i=18446744073709551616;")); !errors.Is(err, ErrIntegerOverflow) {
		t.Fatalf("integer overflow error = %v", err)
	}
	if _, err := ParseCommand([]byte("a=q,q=256;")); !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("out-of-range quiet error = %v", err)
	}
	if _, err := ParseCommand([]byte("a=q,i=1,I=2;")); !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("mixed image selector error = %v", err)
	}

	p := NewParser(Limits{MaxAPCBytes: 8})
	events := p.Feed(apc("a=q", "0123456789"))
	if len(events) != 1 || !errors.Is(events[0].Err, ErrAPCTooLarge) {
		t.Fatalf("oversize events = %#v", events)
	}
	p = NewParser()
	if got := p.Feed([]byte("\x1b_Ga=q;payload")); len(got) != 0 {
		t.Fatalf("truncated feed events = %#v", got)
	}
	got := p.Finish()
	if len(got) != 1 || !errors.Is(got[0].Err, ErrAPCTruncated) {
		t.Fatalf("truncated finish events = %#v", got)
	}

	session := NewSession(graphics.NewScene(graphics.Limits{}))
	first := apc("a=t,i=1,f=32,s=1,v=1,m=1,q=2", "AQ")
	if _, err := session.Feed(first); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Feed(apc("a=t,i=2,m=0,q=2", "ID")); !errors.Is(err, ErrInterleavedUpload) {
		t.Fatalf("interleaved error = %v", err)
	}
	if _, err := session.Feed(apc("a=t,m=0,q=2", "IDBA")); err != nil {
		t.Fatal(err)
	}
}

func TestSessionTruncationAndDeleteAbortPendingUpload(t *testing.T) {
	for _, action := range []string{"finish", "delete"} {
		t.Run(action, func(t *testing.T) {
			scene := graphics.NewScene(graphics.Limits{})
			session := NewSession(scene)
			if _, err := session.Feed(apc("a=T,i=1,f=32,s=1,v=1,m=1,q=2", "AQ")); err != nil {
				t.Fatal(err)
			}
			if action == "finish" {
				if _, err := session.Finish(); err != nil {
					t.Fatalf("Finish error = %v", err)
				}
			} else if _, err := session.Feed(apc("a=d,q=2", "")); err != nil {
				t.Fatal(err)
			}
			if _, err := session.Feed(apc("m=0,q=2", "IDBA")); err == nil {
				t.Fatal("stale continuation unexpectedly succeeded")
			}
			if got := scene.Usage(); got != (graphics.Usage{}) {
				t.Fatalf("stale continuation mutated scene: %#v", got)
			}
		})
	}
}

func TestMalformedPNGDoesNotMutateScene(t *testing.T) {
	good := pngBytes(t, 1, 1)
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	if _, err := session.Feed(apc("a=t,i=1,f=100,q=2", base64.RawStdEncoding.EncodeToString(good[:len(good)-2]))); !errors.Is(err, ErrInvalidPNG) {
		t.Fatalf("malformed PNG error = %v", err)
	}
	if got := scene.Usage(); got.Assets != 0 || got.Placements != 0 {
		t.Fatalf("malformed PNG mutated scene: %#v", got)
	}
}

func TestImageGeometryRejectsOverflowBeforeByteArithmetic(t *testing.T) {
	controls := Controls{Width: ^uint64(0), HasWidth: true, Height: ^uint64(0), HasHeight: true}
	limits := Limits{MaxDimension: ^uint64(0), MaxDecodedPixels: ^uint64(0)}
	if _, _, err := imageGeometry(nil, FormatRGBA, controls, limits); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("overflowing geometry error = %v", err)
	}
}

func TestChunkedTransmitAndDisplayRetainsDisplayAction(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	first := apc("a=T,i=1,f=32,s=1,v=1,m=1,q=2", "AQ")
	if _, err := session.Feed(first); err != nil {
		t.Fatal(err)
	}
	last := apc("m=0,q=2", "IDBA")
	result, err := session.Feed(last)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Mutations) != 1 || result.Mutations[0].Kind != MutationPlacement {
		t.Fatalf("mutations = %#v", result.Mutations)
	}
	if got := scene.Usage(); got.Assets != 1 || got.Placements != 1 {
		t.Fatalf("usage = %#v", got)
	}
}

func TestControlsIgnoreExtensionsAndBoundIntegerFields(t *testing.T) {
	controls, err := ParseControls([]byte("a=p,i=1,N=1,S=2,O=3"))
	if err != nil || controls.ImageID != 1 {
		t.Fatalf("extension controls = %#v, %v", controls, err)
	}
	if _, err := ParseControls([]byte("a=p,s=4294967296")); !errors.Is(err, ErrIntegerOverflow) {
		t.Fatalf("out-of-range uint32 control error = %v", err)
	}
	if _, err := ParseControls([]byte("a=p,z=2147483648")); !errors.Is(err, ErrIntegerOverflow) {
		t.Fatalf("out-of-range int32 control error = %v", err)
	}
}

func TestImplicitPlacementIDsStopAtKittyLimit(t *testing.T) {
	session := NewSession(nil)
	session.nextPlacement = MaxKittyID + 1
	if _, ok := session.takePlacementID(1); ok {
		t.Fatal("implicit placement ID exceeded Kitty's uint32 namespace")
	}
}

func TestUnsupportedRelativeAndCellDeleteControlsFailClosed(t *testing.T) {
	session := NewSession(graphics.NewScene(graphics.Limits{}))
	payload := base64.RawStdEncoding.EncodeToString([]byte{1, 2, 3, 4})
	if _, err := session.Feed(apc("a=t,i=1,f=32,s=1,v=1,q=2", payload)); err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{"a=p,i=1,P=2", "a=p,i=1,H=1", "a=d,d=p,x=1,y=1", "a=d,d=P,x=1,y=1"} {
		if _, err := session.Feed(apc(header, "")); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%q error = %v, want ErrUnsupported", header, err)
		}
	}
}

func TestImageGeometryRejectsRawDecodedByteLimit(t *testing.T) {
	controls := Controls{Width: 2, HasWidth: true, Height: 2, HasHeight: true}
	limits := normalizeLimits(Limits{MaxDecodedBytes: 11})
	if _, _, err := imageGeometry(make([]byte, 12), FormatRGB, controls, limits); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("error = %v, want ErrPayloadTooLarge", err)
	}
}

func TestPNGDecodedByteBudgetAndAssetFormat(t *testing.T) {
	data := pngBytes(t, 2, 2)
	if _, _, err := imageGeometry(data, FormatPNG, Controls{}, normalizeLimits(Limits{MaxDecodedBytes: 15})); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("PNG byte-budget error = %v", err)
	}
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	payload := base64.RawStdEncoding.EncodeToString(data)
	if _, err := session.Feed(apc("a=t,i=1,f=100,q=2", payload)); err != nil {
		t.Fatal(err)
	}
	assetID, ok := session.Image(1)
	if !ok {
		t.Fatal("image mapping missing")
	}
	asset, ok := scene.Snapshot().Asset(assetID)
	if !ok || asset.Format() != graphics.AssetFormatPNG || asset.Blob().Format != graphics.AssetFormatPNG {
		t.Fatalf("asset format = %#v, ok=%v", asset, ok)
	}
}

func TestPlacementFailureEmitsStableProtocolError(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	if _, err := session.Feed(apc("a=t,i=1,f=32,s=1,v=1,q=2", "AQIDBA")); err != nil {
		t.Fatal(err)
	}
	result, err := session.Feed(apc("a=p,i=1,p=7,w=2,q=0", ""))
	if !errors.Is(err, graphics.ErrInvalidPlacement) {
		t.Fatalf("placement error = %v", err)
	}
	if got := result.Bytes(); string(got) != "\x1b_Gi=1;EINVAL\x1b\\" {
		t.Fatalf("placement response = %q", got)
	}
	if len(result.Mutations) != 0 || scene.Usage().Placements != 0 {
		t.Fatalf("failed placement mutated state: result=%#v usage=%#v", result, scene.Usage())
	}
}

func TestFailedImageReplacementPreservesAssetAndPlacements(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{MaxEncodedBytes: 4, MaxDecodedPixels: 4})
	session := NewSession(scene)
	if _, err := session.Feed(apc("a=t,i=1,f=32,s=1,v=1,q=2", "AQIDBA")); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Feed(apc("a=p,i=1,p=7,q=2", "")); err != nil {
		t.Fatal(err)
	}
	assetID, ok := session.Image(1)
	if !ok {
		t.Fatal("original image mapping missing")
	}
	placementID, ok := session.Placement(1, 7)
	if !ok {
		t.Fatal("original placement mapping missing")
	}
	before := scene.Snapshot()
	result, err := session.Feed(apc("a=t,i=1,f=32,s=2,v=1,q=0", "AQIDBAUGBwg"))
	if !errors.Is(err, graphics.ErrEncodedBudget) {
		t.Fatalf("replacement error = %v", err)
	}
	if got := result.Bytes(); string(got) != "\x1b_Gi=1;E2BIG\x1b\\" {
		t.Fatalf("replacement response = %q", got)
	}
	if got, ok := session.Image(1); !ok || got != assetID {
		t.Fatalf("replacement changed image mapping: id=%v ok=%v want=%v", got, ok, assetID)
	}
	if got, ok := session.Placement(1, 7); !ok || got != placementID {
		t.Fatalf("replacement changed placement mapping: id=%v ok=%v want=%v", got, ok, placementID)
	}
	if scene.Snapshot().Generation() != before.Generation() || scene.Usage() != before.Usage() {
		t.Fatalf("failed replacement changed scene: before=%#v after=%#v", before.Usage(), scene.Usage())
	}
	if _, ok := scene.Snapshot().Placement(placementID); !ok {
		t.Fatal("failed replacement removed original placement")
	}
}

func TestFailedDisplayedImageReplacementPreservesOldPlacement(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	if _, err := session.Feed(apc("a=T,i=1,f=32,s=1,v=1,q=2", "AQIDBA")); err != nil {
		t.Fatal(err)
	}
	assetID, ok := session.Image(1)
	if !ok {
		t.Fatal("original image mapping missing")
	}
	placementID, ok := session.Placement(1, 1)
	if !ok {
		t.Fatal("original placement mapping missing")
	}

	result, err := session.Feed(apc("a=T,i=1,f=32,s=1,v=1,w=2,q=0", "AQIDBA"))
	if !errors.Is(err, graphics.ErrInvalidPlacement) {
		t.Fatalf("replacement placement error = %v", err)
	}
	if got := result.Bytes(); string(got) != "\x1b_Gi=1;EINVAL\x1b\\" {
		t.Fatalf("replacement response = %q", got)
	}
	if got, ok := session.Image(1); !ok || got != assetID {
		t.Fatalf("failed displayed replacement changed image: id=%v ok=%v want=%v", got, ok, assetID)
	}
	if got, ok := session.Placement(1, 1); !ok || got != placementID {
		t.Fatalf("failed displayed replacement changed placement: id=%v ok=%v want=%v", got, ok, placementID)
	}
	if got := scene.Usage(); got.Assets != 1 || got.Placements != 1 {
		t.Fatalf("failed displayed replacement usage = %#v", got)
	}
}

func TestDeleteSelectedImagePlacementsAndImageNumberNamespace(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	payload := base64.RawStdEncoding.EncodeToString([]byte{1, 2, 3, 4})
	for range 2 {
		if _, err := session.Feed(apc("a=t,I=7,f=32,s=1,v=1,q=2", payload)); err != nil {
			t.Fatal(err)
		}
	}
	if got := scene.Usage(); got.Assets != 2 || got.Placements != 0 {
		t.Fatalf("numbered uploads collapsed namespaces: %#v", got)
	}
	if _, err := session.Feed(apc("a=p,I=7,p=2,q=2", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Feed(apc("a=p,i=1,p=1,q=2", "")); err != nil {
		t.Fatal(err)
	}
	if got := scene.Usage(); got.Placements != 2 {
		t.Fatalf("placements = %#v", got)
	}
	if _, err := session.Feed(apc("a=d,d=i,i=1,q=2", "")); err != nil {
		t.Fatal(err)
	}
	if got := scene.Usage(); got.Assets != 2 || got.Placements != 1 {
		t.Fatalf("selected delete affected unrelated scene state: %#v", got)
	}
	if _, err := session.Feed(apc("a=d,d=I,I=7,q=2", "")); err != nil {
		t.Fatal(err)
	}
	if got := scene.Usage(); got.Assets != 1 || got.Placements != 0 {
		t.Fatalf("image-number delete = %#v", got)
	}
	if _, ok := session.Image(1); !ok {
		t.Fatal("image ID namespace was removed by image-number delete")
	}
}

func FuzzParserNeverPanics(f *testing.F) {
	f.Add([]byte("text\x1b_Ga=q;\x1b\\"))
	f.Add([]byte("\x1b_Ga=T,m=1;AAAA\x1b\\\x1b_Gm=0;\x1b\\"))
	f.Fuzz(func(t *testing.T, data []byte) {
		p := NewParser(Limits{MaxAPCBytes: 1024, MaxPayloadBytes: 512, MaxUploadBytes: 512})
		_ = p.Feed(data)
		_ = p.Finish()
	})
}

func FuzzSessionNeverPanics(f *testing.F) {
	f.Add([]byte("\x1b_Ga=t,i=1,f=32,s=1,v=1;AQIDBA==\x1b\\"))
	f.Add([]byte("\x1b_Ga=T,f=100,m=1;AAAA\x1b\\\x1b_Gm=0;AAAA\x1b\\"))
	f.Fuzz(func(t *testing.T, data []byte) {
		s := NewSession(graphics.NewScene(graphics.Limits{}), Limits{
			MaxAPCBytes: 4096, MaxPayloadBytes: 2048, MaxUploadBytes: 2048,
			MaxDimension: 128, MaxDecodedPixels: 4096,
		})
		_, _ = s.Feed(data)
		_, _ = s.Finish()
	})
}

func placeWithControls(t *testing.T, cellW, cellH int, imgW, imgH int, header string, chunked bool) graphics.PlacementView {
	t.Helper()
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	session.SetCellPixels(cellW, cellH)
	payload := base64.StdEncoding.EncodeToString(pngBytes(t, imgW, imgH))
	if chunked {
		half := len(payload) / 2 / 4 * 4
		if _, err := session.Feed(apc(header+",m=1", payload[:half])); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Feed(apc("m=0", payload[half:])); err != nil {
			t.Fatal(err)
		}
	} else if _, err := session.Feed(apc(header, payload)); err != nil {
		t.Fatal(err)
	}
	placements := scene.Snapshot().Placements()
	if len(placements) != 1 || scene.Snapshot().Usage().Assets != 1 {
		t.Fatalf("usage = %#v", scene.Snapshot().Usage())
	}
	return placements[0]
}

func TestPlacementSingleColumnOrRowDerivesOther(t *testing.T) {
	tests := []struct {
		name         string
		cellW, cellH int
		imgW, imgH   int
		header       string
		chunked      bool
		cols, rows   int64
	}{
		{"columns only", 10, 20, 4, 4, "a=T,f=100,C=1,c=5", false, 5, 3},
		{"rows only", 10, 20, 4, 4, "a=T,f=100,C=1,r=3", false, 6, 3},
		{"both", 10, 20, 4, 4, "a=T,f=100,C=1,c=5,r=3", false, 5, 3},
		{"wide image columns only", 10, 20, 40, 10, "a=T,f=100,C=1,c=8", false, 8, 1},
		{"crop columns only", 10, 20, 8, 8, "a=T,f=100,C=1,c=4,w=8,h=4", false, 4, 1},
		{"crop rows only", 10, 20, 8, 8, "a=T,f=100,C=1,r=2,w=8,h=4", false, 8, 2},
		{"unknown cell size assumes 1:2", 0, 0, 4, 4, "a=T,f=100,C=1,c=4", false, 4, 2},
		{"unknown cell size rows only", 0, 0, 4, 4, "a=T,f=100,C=1,r=2", false, 4, 2},
		{"minimum one", 10, 20, 100, 1, "a=T,f=100,C=1,c=2", false, 2, 1},
		{"zero means unset", 10, 20, 4, 4, "a=T,f=100,C=1,c=5,r=0", false, 5, 3},
		{"chunked rows only", 10, 20, 4, 4, "a=T,f=100,C=1,r=3", true, 6, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := placeWithControls(t, tt.cellW, tt.cellH, tt.imgW, tt.imgH, tt.header, tt.chunked)
			cells := p.Cells()
			if cells.Width != tt.cols || cells.Height != tt.rows {
				t.Fatalf("cells = %dx%d, want %dx%d", cells.Width, cells.Height, tt.cols, tt.rows)
			}
		})
	}
}

func TestPlacementCellsScaleDestination(t *testing.T) {
	tests := []struct {
		name                 string
		cellW, cellH         int
		imgW, imgH           int
		header               string
		want                 graphics.PixelRect
		explicitC, explicitR bool
	}{
		{"columns only", 10, 20, 1600, 400, "a=T,f=100,C=1,c=40", graphics.PixelRect{Width: 400, Height: 100}, true, false},
		{"columns only keeps aspect", 10, 20, 1600, 1200, "a=T,f=100,C=1,c=24", graphics.PixelRect{Width: 240, Height: 180}, true, false},
		{"rows only", 10, 20, 300, 1200, "a=T,f=100,C=1,r=8", graphics.PixelRect{Width: 40, Height: 160}, false, true},
		{"rows only rounds", 10, 20, 3, 7, "a=T,f=100,C=1,r=1", graphics.PixelRect{Width: 9, Height: 20}, false, true},
		{"both stretch", 10, 20, 1600, 1200, "a=T,f=100,C=1,c=24,r=6", graphics.PixelRect{Width: 240, Height: 120}, true, true},
		{"neither keeps native size", 10, 20, 64, 32, "a=T,f=100,C=1", graphics.PixelRect{Width: 64, Height: 32}, false, false},
		{"sub-cell offsets kept", 10, 20, 40, 40, "a=T,f=100,C=1,c=2,r=1,X=3,Y=4", graphics.PixelRect{X: 3, Y: 4, Width: 17, Height: 16}, true, true},
		{"offset clamped to cell", 10, 20, 40, 40, "a=T,f=100,C=1,c=2,r=1,X=15,Y=25", graphics.PixelRect{X: 15, Y: 25, Width: 11, Height: 1}, true, true},
		{"columns only with offset", 10, 20, 1600, 400, "a=T,f=100,C=1,c=40,X=5", graphics.PixelRect{X: 5, Width: 395, Height: 99}, true, false},
		{"unknown cell size both axes keeps native size", 0, 0, 64, 32, "a=T,f=100,C=1,c=4,r=2", graphics.PixelRect{Width: 64, Height: 32}, true, true},
		{"unknown cell size keeps native size", 0, 0, 64, 32, "a=T,f=100,C=1,c=40", graphics.PixelRect{Width: 64, Height: 32}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := placeWithControls(t, tt.cellW, tt.cellH, tt.imgW, tt.imgH, tt.header, false)
			if got := p.Destination(); got != tt.want {
				t.Fatalf("destination = %#v, want %#v", got, tt.want)
			}
			if p.ExplicitColumns() != tt.explicitC || p.ExplicitRows() != tt.explicitR {
				t.Fatalf("explicit = (%v,%v), want (%v,%v)", p.ExplicitColumns(), p.ExplicitRows(), tt.explicitC, tt.explicitR)
			}
		})
	}
}

func TestPlacementRePutWithoutCellsResetsGeometry(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	session.SetCellPixels(10, 20)
	payload := base64.StdEncoding.EncodeToString(pngBytes(t, 1600, 400))
	if _, err := session.Feed(apc("a=t,f=100,i=7,q=2", payload)); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		header               string
		cells                graphics.CellRect
		dest                 graphics.PixelRect
		explicitC, explicitR bool
	}{
		{"a=p,i=7,p=1,C=1,c=40,q=2", graphics.CellRect{Width: 40, Height: 5}, graphics.PixelRect{Width: 400, Height: 100}, true, false},
		{"a=p,i=7,p=1,C=1,q=2", graphics.CellRect{}, graphics.PixelRect{Width: 1600, Height: 400}, false, false},
	} {
		if _, err := session.Feed(apc(step.header, "")); err != nil {
			t.Fatalf("%s: %v", step.header, err)
		}
		placements := scene.Snapshot().Placements()
		if len(placements) != 1 {
			t.Fatalf("%s: placements = %d, want 1", step.header, len(placements))
		}
		p := placements[0]
		if p.Cells() != step.cells || p.Destination() != step.dest || p.ExplicitColumns() != step.explicitC || p.ExplicitRows() != step.explicitR {
			t.Fatalf("%s: cells=%#v dest=%#v explicit=(%v,%v)", step.header, p.Cells(), p.Destination(), p.ExplicitColumns(), p.ExplicitRows())
		}
	}
}

func TestPlacementCellsScaleOverflow(t *testing.T) {
	scene := graphics.NewScene(graphics.Limits{})
	session := NewSession(scene)
	session.SetCellPixels(10, 20)
	payload := base64.StdEncoding.EncodeToString(pngBytes(t, 4, 4))
	_, err := session.Feed(apc("a=T,f=100,C=1,c=4611686018427387904", payload))
	if !errors.Is(err, ErrIntegerOverflow) {
		t.Fatalf("err = %v, want %v", err, ErrIntegerOverflow)
	}
	if n := len(scene.Snapshot().Placements()); n != 0 {
		t.Fatalf("placements = %d, want 0", n)
	}
}

func TestPlacementZeroColumnsAndRowsMeansAuto(t *testing.T) {
	p := placeWithControls(t, 10, 20, 4, 4, "a=T,f=100,C=1,c=0,r=0", false)
	if !p.Cells().Empty() {
		t.Fatalf("cells = %#v, want none", p.Cells())
	}
}

func TestDeriveCells(t *testing.T) {
	const maxInt64 = int64(^uint64(0) >> 1)
	tests := []struct {
		name                                            string
		given, givenSrc, otherSrc, givenCell, otherCell int64
		want                                            int64
		wantOK                                          bool
	}{
		{"exact division", 4, 4, 4, 10, 20, 2, true},
		{"rounds up", 5, 4, 4, 10, 20, 3, true},
		{"tiny result is at least one", 1, 1000, 1, 1, 1, 1, true},
		{"overflow", maxInt64, 1, 1000, 1000, 1, 0, false},
		{"zero source", 5, 0, 4, 10, 20, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := deriveCells(tt.given, tt.givenSrc, tt.otherSrc, tt.givenCell, tt.otherCell)
			if got != tt.want || ok != tt.wantOK {
				t.Fatalf("deriveCells = %d, %v; want %d, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestSessionEvictsOffscreenAndUnplacedAssetsUnderBudget(t *testing.T) {
	t.Run("evicts scrolled-off asset before rejecting new upload", func(t *testing.T) {
		scene := graphics.NewScene(graphics.Limits{
			MaxAssets:                2,
			MaxEncodedBytes:          6,
			MaxDecodedPixels:         2,
			MaxEncodedBytesPerAsset:  3,
			MaxDecodedPixelsPerAsset: 1,
		})
		session := NewSession(scene)
		payload := base64.RawStdEncoding.EncodeToString([]byte{1, 2, 3})

		// Image 1 placed on screen, then scrolled completely above row 0.
		if _, err := session.Feed([]byte("\x1b_Ga=T,i=1,f=24,s=1,v=1;" + payload + "\x1b\\")); err != nil {
			t.Fatalf("upload 1: %v", err)
		}
		p1 := scene.Snapshot().Placements()[0]
		offscreen := p1.Spec()
		offscreen.Destination.Y = -20
		if err := scene.UpdatePlacement(p1.ID(), offscreen); err != nil {
			t.Fatalf("scroll 1: %v", err)
		}

		// Image 2 placed on screen (visible).
		if _, err := session.Feed([]byte("\x1b_Ga=T,i=2,f=24,s=1,v=1;" + payload + "\x1b\\")); err != nil {
			t.Fatalf("upload 2: %v", err)
		}

		// Image 3 must evict scrolled-off image 1 and keep visible image 2.
		if _, err := session.Feed([]byte("\x1b_Ga=T,i=3,f=24,s=1,v=1;" + payload + "\x1b\\")); err != nil {
			t.Fatalf("upload 3 should evict off-screen image 1: %v", err)
		}
		if _, ok := session.Image(1); ok {
			t.Fatalf("image 1 should have been evicted")
		}
		if _, ok := session.Image(2); !ok {
			t.Fatalf("visible image 2 must not be evicted")
		}
		if _, ok := session.Image(3); !ok {
			t.Fatalf("image 3 should be present")
		}

		// Image 4 must fail because both remaining images (2 and 3) are visible.
		if _, err := session.Feed([]byte("\x1b_Ga=T,i=4,f=24,s=1,v=1;" + payload + "\x1b\\")); !errors.Is(err, graphics.ErrTooManyAssets) && !errors.Is(err, graphics.ErrEncodedBudget) {
			t.Fatalf("upload 4 err = %v, want budget error when all assets are visible", err)
		}
	})

	t.Run("evicts unplaced assets left after d=a clear", func(t *testing.T) {
		scene := graphics.NewScene(graphics.Limits{
			MaxAssets:                1,
			MaxEncodedBytes:          3,
			MaxDecodedPixels:         1,
			MaxEncodedBytesPerAsset:  3,
			MaxDecodedPixelsPerAsset: 1,
		})
		session := NewSession(scene)
		payload := base64.RawStdEncoding.EncodeToString([]byte{1, 2, 3})

		if _, err := session.Feed([]byte("\x1b_Ga=T,i=1,f=24,s=1,v=1;" + payload + "\x1b\\")); err != nil {
			t.Fatalf("upload 1: %v", err)
		}
		if _, err := session.Feed([]byte("\x1b_Ga=d,d=a\x1b\\")); err != nil {
			t.Fatalf("clear placements: %v", err)
		}
		if _, err := session.Feed([]byte("\x1b_Ga=T,i=2,f=24,s=1,v=1;" + payload + "\x1b\\")); err != nil {
			t.Fatalf("upload 2 after clear should evict unplaced image 1: %v", err)
		}
		if _, ok := session.Image(2); !ok {
			t.Fatalf("image 2 should be present")
		}
	})
}
