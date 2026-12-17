# Image input and generation

[简体中文](IMAGES.md)

## Sending and receiving images

Paste a screenshot into the TUI with Ctrl+V or Alt+V and type beside `[Image #1]`. Removing the placeholder before sending deletes the temporary image. WSL needs Windows interoperability and `powershell.exe` on `PATH`. Over SSH or without a desktop, supply a readable file path. Each message accepts up to eight images of up to 20 MiB each.

Telegram and Feishu can receive images and deliver images or files. WeCom and QQ accept images and return paths on the NekoCode host. For Headless, ACP and HTTP input formats, see the [attachment protocol](../../developers/IMAGE_ATTACHMENTS.en.md).

## Model settings

- `providers[].models[].vision` overrides vision detection for the main model. A vision-capable model receives images directly. Compaction uses text. The TUI scales the long side to at most 1568 pixels, stores opaque images as JPEG and transparent ones as PNG, and preserves GIFs.
- `image_understand_models` configures a separate vision model using `openai` or `anthropic`. One model supports both modes. The default `fast` mode scales PNG/JPEG to at most 1280 pixels on the long side. `accurate` uses the original for tasks such as OCR. The first entry is the default in both modes. Set `model` to another configured name to switch models. The role needs access to `image_understand`.
- `image_gen_models` configures image generation. See the [configuration example](../configuration/CONFIGURATION_GUIDE.en.md). When the same role switches models, historical images follow the new model’s vision capabilities.

To add an image during a run, the executor needs `image_understand`. If only the main model supports vision, attach it to the next new message. Reattach an earlier image when asking a different role to inspect it.

### Generate and recover images

Generation prompts accept up to 800 Unicode characters. The default is 1328 × 1328 pixels. Supply both custom dimensions, up to 32768 pixels per side and 25 million pixels in total. `seed=-1` selects a random seed. If the service accepted the job but download failed, pass only `resume_id` within the original session, workspace and task to resume retrieval. The process keeps the latest 128 receipts. After restarting, check the provider’s task record before resubmitting.
