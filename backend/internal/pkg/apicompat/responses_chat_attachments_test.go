package apicompat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesChatAttachments(t *testing.T) {
	const pdf = `{"type":"input_file","filename":"预算.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjcK"}`
	const file = `{"type":"file","file":{"filename":"预算.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjcK"}}`
	const audio = `{"type":"input_audio","audio_url":"data:audio/wav;base64,QUJD"}`
	const wav = `{"type":"input_audio","input_audio":{"format":"wav","data":"QUJD"}}`
	for _, tt := range []struct{ name, input, want string }{
		{"mixed", `[{"role":"user","content":[{"type":"input_text","text":" 前\n"},` + pdf + `,{"type":"input_image","image_url":"data:image/png;base64,QUJD"},` + audio + `,{"type":"input_text","text":"后 "}]}]`,
			`[{"type":"text","text":" 前\n"},` + file + `,{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}},` + wav + `,{"type":"text","text":"后 "}]`},
		{"pdf only", `[{"type":"message","role":"user","content":[` + pdf + `]}]`, `[` + file + `]`},
		{"audio only", `[{"role":"user","content":[` + audio + `]}]`, `[` + wav + `]`},
		{"single file", `[{"role":"user","content":` + pdf + `}]`, `[` + file + `]`},
		{"single audio", `[{"role":"user","content":` + audio + `}]`, `[` + wav + `]`},
		{"top level file", `[` + pdf + `]`, `[` + file + `]`},
		{"top level audio", `[` + audio + `]`, `[` + wav + `]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := &ResponsesRequest{Model: "gpt-6.3-astra", Input: json.RawMessage(tt.input)}
			got, err := ResponsesToChatCompletionsRequest(req)
			require.NoError(t, err)
			require.Len(t, got.Messages, 1)
			require.Equal(t, "user", got.Messages[0].Role)
			require.JSONEq(t, tt.want, string(got.Messages[0].Content))
			require.Equal(t, tt.input, string(req.Input))
			if strings.Contains(tt.input, "input_audio") {
				_, err = ChatCompletionsToResponses(got)
				require.ErrorIs(t, err, ErrUnsupportedInputAudio)
				_, err = ChatCompletionsToResponsesForGemini(got)
				require.NoError(t, err)
			} else {
				back, err := ChatCompletionsToResponses(got)
				require.NoError(t, err)
				var items []ResponsesInputItem
				require.NoError(t, json.Unmarshal(back.Input, &items))
				require.Len(t, items, 1)
				require.JSONEq(t, `[`+pdf+`]`, string(items[0].Content))
			}
		})
	}
}

func TestResponsesChatAttachmentAudioFormats(t *testing.T) {
	for mime, format := range map[string]string{"wav": "wav", "mpeg": "mp3", "ogg": "ogg", "mp4": "mp4", "flac": "flac", "aac": "aac"} {
		t.Run(mime, func(t *testing.T) {
			input := fmt.Sprintf(`[{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/%s;base64,UklGRg=="}]}]`, mime)
			got, err := ResponsesToChatCompletionsRequest(&ResponsesRequest{Input: json.RawMessage(input)})
			require.NoError(t, err)
			require.Len(t, got.Messages, 1)
			require.JSONEq(t, fmt.Sprintf(`[{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"%s"}}]`, format), string(got.Messages[0].Content))
			_, err = ChatCompletionsToResponsesForGemini(got)
			require.NoError(t, err)
		})
	}
}

func TestResponsesChatAttachmentRejectsLossyConversion(t *testing.T) {
	const audio = `{"type":"input_audio","audio_url":"data:audio/wav;base64,QUJD"}`
	const pdf = `{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,JVBERi0="}`
	badParts := map[string]string{
		"masked audio type":      `{"type":"input_audio","type":"input_text","text":"lost","audio_url":"data:audio/wav;base64,QUJD"}`,
		"masked file type":       `{"type":"input_file","type":"input_text","text":"lost","file_data":"data:application/pdf;base64,JVBERi0="}`,
		"wrong audio envelope":   `{"type":"input_audio","input_audio":{"data":"QUJD","format":"wav"}}`,
		"extra text on file":     `{"type":"input_file","text":"lost","file_data":"data:application/pdf;base64,JVBERi0="}`,
		"bad base64 boundary":    `{"type":"input_audio","audio_url":"data:audio/wav;base64,` + strings.Repeat("A", 1020) + `YQ==QUJD"}`,
		"bad audio newline":      `{"type":"input_audio","audio_url":"data:audio/wav;base64,QUJD\n\n\n\n"}`,
		"missing file":           `{"type":"input_file"}`,
		"remote file":            `{"type":"input_file","file_url":"https://private.invalid/report.pdf"}`,
		"file reference":         `{"type":"input_file","file_id":"file-private"}`,
		"conflicting references": `{"type":"input_file","file_id":"file-private","file_data":"data:application/pdf;base64,JVBERi0="}`,
		"bad file":               `{"type":"input_file","file_data":"data:application/pdf;base64,!"}`,
		"wrong file mime":        `{"type":"input_file","file_data":"data:audio/wav;base64,QUJD"}`,
		"bad filename":           `{"type":"input_file","filename":123,"file_data":"data:application/pdf;base64,JVBERi0="}`,
		"missing audio":          `{"type":"input_audio","audio_url":null}`,
		"empty audio":            `{"type":"input_audio","audio_url":"data:audio/mpeg;base64,"}`,
		"remote audio":           `{"type":"input_audio","audio_url":"https://private.invalid/audio.wav"}`,
		"unsupported codec":      `{"type":"input_audio","audio_url":"data:audio/webm;base64,QUJD"}`,
		"noncanonical audio":     `{"type":"input_audio","audio_url":"data:audio/wav;base64,AB=="}`,
		"trailing data":          `{"type":"input_audio","audio_url":"data:audio/wav;base64,UklGRg==QUJD"}`,
		"ambiguous audio":        `{"type":"input_audio","audio_url":"data:audio/wav;base64,QUJD","input_audio":{"format":"mp3","data":"YQ=="}}`,
		"duplicate url":          `{"type":"input_audio","audio_url":"https://private.invalid","audio_url":"data:audio/wav;base64,QUJD"}`,
		"duplicate file":         `{"type":"input_file","file_data":"https://private.invalid","file_data":"data:application/pdf;base64,JVBERi0="}`,
		"bad text":               audio + `,{"type":"input_text","text":73}`,
		"bad sibling":            `{"type":"input_image","file_id":"file-private"},` + pdf,
		"unknown sibling":        pdf + `,{"type":"input_video_reference","video_id":"video_1"}`,
	}
	cases := map[string]string{
		"unsupported message type": `[{"type":"unknown","role":"user","content":[` + pdf + `]}]`,
		"missing audio type":       `[{"role":"user","content":[{"type":"input_text","text":"lost"},{"audio_url":"data:audio/wav;base64,QUJD"}]}]`,
		"missing file type":        `[{"role":"user","content":{"file_data":"data:application/pdf;base64,JVBERi0="}}]`,
		"escaped duplicate role":   `[{"role":"assistant","r\u006fle":"user","content":[{"type":"in\u0070ut_file","file_data":"data:application/pdf;base64,JVBERi0="}]}]`,
		"wrong role type":          `[{"role":42,"content":[` + pdf + `]}]`,
		"ambiguous role":           `[{"role":"system","role":"user","content":[` + audio + `]}]`,
		"masked content":           `[{"role":"user","content":[` + pdf + `],"content":"lost"}]`,
		"extra text":               `[{"role":"user","content":[` + pdf + `],"text":"lost"}]`,
		"masked top level":         `[{"type":"input_audio","type":"input_text","text":"lost","audio_url":"data:audio/wav;base64,QUJD"}]`,
		"non-user array":           `[{"role":"assistant","content":[` + pdf + `]}]`,
		"non-user object":          `[{"role":"developer","content":` + audio + `}]`,
		"non-user standalone":      `[{"role":"system","type":"input_audio","audio_url":"data:audio/wav;base64,QUJD"}]`,
		"invalid top-level":        `[{"type":"input_text","text":"start"},{"type":"input_file","file_url":"https://private.invalid"}]`,
		"invalid object":           `[{"role":"user","content":{"type":"input_audio","audio_url":"private"}}]`,
	}
	for name, part := range badParts {
		cases[name] = `[{"role":"user","content":[{"type":"input_text","text":"do not send alone"},` + part + `]}]`
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			require.True(t, json.Valid([]byte(input)), "fixture must reach content validation")
			got, err := ResponsesToChatCompletionsRequest(&ResponsesRequest{Input: json.RawMessage(input)})
			require.ErrorContains(t, err, "invalid attachment for Chat Completions")
			require.Nil(t, got)
			require.NotContains(t, err.Error(), "private")
			require.NotContains(t, err.Error(), "QUJD")
		})
	}
}
