// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/JunoVM/junocode/internal/provider"
)

// viewImageTool is view_image: it attaches a PNG, JPEG, GIF or WebP of the
// workspace to the tool result so a vision model sees it (GUI checks on
// screenshots). A model without vision gets an error from its provider.
func (a *Agent) viewImageTool() *tool {
	return &tool{
		name: "view_image",
		desc: "Look at an image file of the workspace (PNG, JPEG, GIF or WebP, up to 4 MiB), such as a screenshot: the picture is shown " +
			"to you after this call. Use it to check what a GUI shows; describe what you actually see, never what you expect.",
		schema: `{"type":"object","additionalProperties":false,"properties":{"filePath":{"type":"string"}},"required":["filePath"]}`,
		prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
			var r struct {
				Path string `json:"filePath"`
			}
			if err := parse(raw, &r); err != nil {
				return "", "", nil, err
			}
			return "", "", func(ctx context.Context) (string, error) {
				b, err := a.readBytes(ctx, r.Path)
				if err != nil {
					return "", err
				}
				mime := http.DetectContentType(b)
				switch mime {
				case "image/png", "image/jpeg", "image/gif", "image/webp":
				default:
					return "", fmt.Errorf("%s is %s, not a PNG, JPEG, GIF or WebP image", r.Path, mime)
				}
				a.images[id] = []provider.Image{{Mime: mime, Data: base64.StdEncoding.EncodeToString(b)}}
				return fmt.Sprintf("%s (%s, %d bytes) is attached below", r.Path, mime, len(b)), nil
			}, nil
		},
	}
}
