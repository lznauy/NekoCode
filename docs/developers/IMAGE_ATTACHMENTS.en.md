# Image attachments

[简体中文](IMAGE_ATTACHMENTS.md)

Each `Input.Images` entry carries a local path and a label. The label `[Image #N]` must appear in the text. `ImageAttachmentsEnabled` requires a vision-capable model or access to `image_understand` for the current role. A message can carry up to eight images of 20 MiB each.

Runtime stages images in `~/.nekocode/tmp/images/<session>/` and releases connector originals after admission. Cancellation discards staged copies. Vision models receive native image parts. Other models use an authorized tool. Deleting the session cleans up its attachments. [User controls and model settings](../users/daily/IMAGES.en.md)

### Headless over stdio

```json
{"type":"user","id":"u1","content":[{"type":"text","text":"Describe this image"},{"type":"image","path":"uploads/shot.jpg"}]}
```

Both the supplied path and the resolved symlink target must be inside the subprocess working directory, or an absolute path inside `--attachment-dir DIR` when configured (which is also mounted as a read-only workspace root). The adapter generates labels in block order, including for image-only input.

### ACP

`session/prompt` accepts `{"type":"image","data":"<base64>","mimeType":"image/png"}`. Check `promptCapabilities.image` at initialization. The whole frame limit of about 27.67 MiB includes images, text and JSON. Invalid data returns `-32602` and storage errors return `-32000`.

### HTTP and messaging

`POST /input` accepts `{"text":"[Image #1]","images":[{"label":"[Image #1]","path":"/tmp/a.png"}]}`. The local server resolves the path. IM connectors check pairing before download. `deliver_file` sends authorized files of up to 50 MiB to Telegram or Feishu. It defaults to the originating channel. Local callers must select a connector, and only an explicit `connector:"*"` broadcasts.
