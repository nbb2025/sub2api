package apicompat

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tidwall/gjson"
)

// ErrResponsesChatAttachment identifies client input that cannot be forwarded
// losslessly. Messages must not echo attachment contents, names or URLs.
var ErrResponsesChatAttachment = errors.New("invalid attachment for Chat Completions")

// Inspect the original message and its immediate parts, before decoding into
// maps can hide an attachment behind a second type, role or content field.
// Do not descend into tool arguments, quoted JSON, or unrelated history.
func ambiguousResponsesChatAttachment(raw json.RawMessage) bool {
	if !bytes.Contains(raw, []byte("input_file")) && !bytes.Contains(raw, []byte("input_audio")) &&
		!bytes.Contains(raw, []byte("file_data")) && !bytes.Contains(raw, []byte("audio_url")) &&
		!bytes.Contains(raw, []byte(`\u`)) {
		return false
	}

	attachment, invalid := false, false
	var inspect func(gjson.Result, bool)
	inspect = func(object gjson.Result, message bool) {
		if !object.IsObject() {
			return
		}
		seen := make(map[string]bool)
		var kind string
		object.ForEach(func(key, value gjson.Result) bool {
			name := strings.ToLower(key.Str)
			if seen[name] {
				invalid = true
			}
			seen[name] = true
			switch name {
			case "type":
				kind = value.Str
				if value.Str == "input_file" || value.Str == "input_audio" {
					attachment = true
					if key.Str != "type" {
						invalid = true
					}
				}
			case "role":
				if value.Str != "user" || key.Str != "role" {
					invalid = true
				}
			case "content":
				if message {
					if key.Str != "content" {
						invalid = true
					}
					if value.IsArray() {
						value.ForEach(func(_, part gjson.Result) bool { inspect(part, false); return true })
					} else {
						inspect(value, false)
					}
				}
			}
			return true
		})
		if seen["file_data"] || seen["audio_url"] {
			attachment = true
			if kind != "input_file" && kind != "input_audio" {
				invalid = true
			}
		}
		if message && seen["content"] && (seen["text"] || (kind != "" && kind != "message")) {
			invalid = true
		}
	}
	inspect(gjson.ParseBytes(raw), true)
	return attachment && invalid
}

// Only inline user content crosses this bridge. Do not resolve URLs or assume
// that a Responses file ID belongs to the selected Chat upstream.
func responsesChatAttachment(part map[string]json.RawMessage, role string) (ChatContentPart, error) {
	kind := rawString(part["type"])
	if role != "user" || (part["role"] != nil && rawString(part["role"]) != "user") {
		return ChatContentPart{}, fmt.Errorf("%w: %s requires a user message", ErrResponsesChatAttachment, kind)
	}
	for key := range part {
		if key == "type" || key == "role" || (kind == "input_file" && (key == "filename" || key == "file_data")) || (kind == "input_audio" && key == "audio_url") {
			continue
		}
		return ChatContentPart{}, fmt.Errorf("%w: unsupported %s fields, use inline data only", ErrResponsesChatAttachment, kind)
	}
	if kind == "input_file" {
		name, data := rawString(part["filename"]), rawString(part["file_data"])
		header, encoded, _ := strings.Cut(data, ",")
		if (part["filename"] != nil && strings.TrimSpace(name) == "") || !strings.EqualFold(header, "data:application/pdf;base64") || !validInlineAttachmentData(encoded) {
			return ChatContentPart{}, fmt.Errorf("%w: input_file requires inline base64 PDF file_data and a valid filename if supplied", ErrResponsesChatAttachment)
		}
		return ChatContentPart{Type: "file", File: &ChatFile{Filename: name, FileData: data}}, nil
	}

	// Match the existing Chat audio formats. audio/mp4 represents both MP4
	// and M4A. Do not relabel other containers (e.g. WebM) or transcode them.
	header, encoded, _ := strings.Cut(rawString(part["audio_url"]), ",")
	format := map[string]string{
		"data:audio/wav;base64": "wav", "data:audio/mpeg;base64": "mp3", "data:audio/ogg;base64": "ogg",
		"data:audio/flac;base64": "flac", "data:audio/aac;base64": "aac", "data:audio/mp4;base64": "mp4",
	}[strings.ToLower(header)]
	if format == "" || !validInlineAttachmentData(encoded) {
		return ChatContentPart{}, fmt.Errorf("%w: input_audio requires an inline base64 audio_url (WAV, MP3, Ogg, FLAC, AAC or MP4)", ErrResponsesChatAttachment)
	}
	audio, err := json.Marshal(struct {
		Data   string `json:"data"`
		Format string `json:"format"`
	}{Data: encoded, Format: format})
	if err != nil {
		return ChatContentPart{}, err
	}
	return ChatContentPart{Type: "input_audio", InputAudio: audio}, nil
}

// Validate without retaining a decoded copy of a potentially large recording.
// A streaming decoder alone may accept padding at an internal read boundary.
func validInlineAttachmentData(data string) bool {
	if data == "" || len(data)%4 != 0 || strings.ContainsAny(data, "\r\n") {
		return false
	}
	if first := strings.IndexByte(data, '='); first >= 0 && first < len(data)-2 {
		return false
	}
	n, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(data)))
	return err == nil && n > 0
}
