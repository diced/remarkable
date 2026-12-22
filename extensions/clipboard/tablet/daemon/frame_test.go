package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestFragmentedFrameMatchesJSON(t *testing.T) {
	const prefix = `{"op":"item","data":"`
	const suffix = "\"}\n"
	body := strings.Repeat("/", 3*frameBufferSize)
	check := func(line string) {
		t.Helper()
		var want packet
		valid := json.Unmarshal([]byte(line), &want) == nil
		// Shift every group boundary and include a following message in
		// the same read to catch accidental consumption of the next line.
		for size := frameBufferSize; size < frameBufferSize+4; size++ {
			var got packet
			in := bufio.NewReaderSize(strings.NewReader(line+"{\"op\":\"clear\"}\n"), size)
			err := readFrame(in, &got)
			if (err == nil) != valid || valid && !reflect.DeepEqual(got, want) {
				t.Fatalf("JSON mismatch, valid=%v buffer=%d error=%v", valid, size, err)
			}
			var next packet
			if readFrame(in, &next) != nil || next.Op != "clear" {
				t.Fatal("lost following frame")
			}
		}
	}
	for _, payload := range []string{
		body, body + "YQ==", body + "YWI=", body + "YQ", body + "!!!!",
		body + `\u002f///`, body + `\////`, body + `\rAAAA`, body + "\rAAAA",
		body + `","hash":"tail`, body + `","data":"YQ==`, body + `","manual":true,"kind":"png`,
	} {
		check(prefix + payload + suffix)
	}
	check(prefix + body + "\"}\r\n")
	check(`{"op":"item","data" : "` + body + suffix)
	check(`{"op":"item","other":{"n":1,"data":"` + body + "\"}}\n")

	// A padded group exactly at a fragment boundary must not cause the
	// following fragment to be accepted as a second Base64 stream.
	boundary := (frameBufferSize - len(prefix) + 3) / 4 * 4
	for _, pad := range []string{"YQ==", "YWI="} {
		check(prefix + body[:boundary-4] + pad + suffix)
		check(prefix + body[:boundary-4] + pad + body + suffix)
	}
	for _, broken := range []string{prefix + body + "\"}", prefix + body + "\n" + body + suffix} {
		if readFrame(bufio.NewReader(strings.NewReader(broken)), &packet{}) == nil {
			t.Fatal("accepted incomplete frame")
		}
	}
}

func TestFrameLimitIncludesReadAhead(t *testing.T) {
	const first = "{\"op\":\"clear\"}\n"
	p := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", "small", true)
	var message bytes.Buffer
	if err := writeItem(&message, &p); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{maxFrame, maxFrame + 1} {
		h, _ := testSender(t, mac)
		data := bytes.Repeat([]byte(" "), len(first)+size)
		copy(data, first)
		copy(data[len(data)-message.Len():], message.Bytes())
		r := bytes.NewReader(data)
		stream(clipboardStream{r, io.Discard, io.NopCloser(r)}, h, tablet, "")
		if _, item := h.snapshot(mac); (item != nil) != (size == maxFrame) {
			t.Fatalf("incorrect frame limit at %d bytes", size)
		}
	}
}

func BenchmarkReadFrame(b *testing.B) {
	p := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", strings.Repeat("x", maxBytes), true)
	for _, order := range []string{"data_last", "data_middle"} {
		b.Run(order, func(b *testing.B) {
			var wire bytes.Buffer
			var err error
			if order == "data_last" {
				err = writeItem(&wire, &p)
			} else {
				err = json.NewEncoder(&wire).Encode(&p)
			}
			if err != nil {
				b.Fatal(err)
			}
			source := bytes.NewReader(wire.Bytes())
			in := bufio.NewReaderSize(source, frameBufferSize)
			b.ReportAllocs()
			for b.Loop() {
				source.Reset(wire.Bytes())
				in.Reset(source)
				var got packet
				if err := readFrame(in, &got); err != nil || len(got.Data) != len(p.Data) {
					b.Fatal("read frame failed")
				}
			}
		})
	}
}
