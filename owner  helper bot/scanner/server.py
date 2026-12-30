"""
Offline Local Content Safety Scanner for Owner Helper Bot.
Runs completely locally on CPU (no paid API, no external data upload).

Provides:
  - GET  /health -> readiness + loaded models
  - POST /scan?threshold=0.60 -> accepts raw image/webp/png/jpeg/gif bytes,
                                 returns {"safe": bool, "category": str, "confidence": float, "reason": str}

Models:
  - NudeNet (NudeDetector) for explicit nudity detection
  - Optional local weapon ONNX model (set WEAPON_MODEL_PATH or place at scanner/models/weapon.onnx)
"""

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse
import io
import json
import os
import shutil
import subprocess
import tempfile
import traceback

import numpy as np
from PIL import Image
from nudenet import NudeDetector

# Only flag clearly explicit/unsafe NSFW classes to avoid false bans on normal selfies/memes.
EXPLICIT_NUDITY_CLASSES = {
    "FEMALE_GENITALIA_EXPOSED": "exposed female genitalia",
    "MALE_GENITALIA_EXPOSED": "exposed male genitalia",
    "FEMALE_BREAST_EXPOSED": "exposed breast",
    "ANUS_EXPOSED": "exposed anus",
    "BUTTOCKS_EXPOSED": "exposed buttocks",
}

HOST = os.environ.get("SCANNER_HOST", "127.0.0.1")
PORT = int(os.environ.get("SCANNER_PORT", "8787"))
WEAPON_MODEL_PATH = os.environ.get(
    "WEAPON_MODEL_PATH",
    os.path.join(os.path.dirname(os.path.abspath(__file__)), "models", "weapon.onnx"),
)

print("[scanner] Loading NudeNet detector (first run may download the local ONNX model once)...")
detector = NudeDetector()
print("[scanner] NudeNet loaded successfully.")

weapon_session = None
weapon_input_name = None
if os.path.isfile(WEAPON_MODEL_PATH):
    try:
        import onnxruntime as ort

        weapon_session = ort.InferenceSession(WEAPON_MODEL_PATH, providers=["CPUExecutionProvider"])
        weapon_input_name = weapon_session.get_inputs()[0].name
        print(f"[scanner] Optional weapon ONNX model loaded: {WEAPON_MODEL_PATH}")
    except Exception as exc:
        print(f"[scanner] Warning: failed to load optional weapon model ({WEAPON_MODEL_PATH}): {exc}")
else:
    print(f"[scanner] Optional weapon model not found at {WEAPON_MODEL_PATH} (nudity detection active).")


def decode_to_rgb_image(raw_bytes: bytes) -> Image.Image:
    """Decode JPEG, PNG, WebP (stickers), or GIF into RGB, compositing transparency onto white
    so transparent Telegram stickers don't turn black and fool NudeNet."""
    with Image.open(io.BytesIO(raw_bytes)) as img:
        img.seek(0)
        if img.mode in ("RGBA", "LA") or (img.mode == "P" and "transparency" in img.info):
            rgba = img.convert("RGBA")
            bg = Image.new("RGB", rgba.size, (255, 255, 255))
            bg.paste(rgba, mask=rgba.split()[3])
            return bg
        return img.convert("RGB")


def extract_video_frames(raw_bytes: bytes, ext: str = ".webm", max_frames: int = 6):
    """Use ffmpeg to extract up to max_frames frames at 2 fps (white-padded alpha) from a video/webm sticker or GIF."""
    if not shutil.which("ffmpeg"):
        print("[scanner] Warning: ffmpeg not found; cannot scan video sticker.")
        return []
    tmp_dir = tempfile.mkdtemp(prefix="oh_vid_")
    in_path = os.path.join(tmp_dir, "input" + ext)
    out_pattern = os.path.join(tmp_dir, "frame_%02d.png")
    frames = []
    try:
        with open(in_path, "wb") as f:
            f.write(raw_bytes)
        cmd = [
            "ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
            "-c:v", "libvpx-vp9" if ext == ".webm" else "auto",
            "-i", in_path,
            "-vf", "fps=2",
            "-frames:v", str(max_frames),
            out_pattern,
        ]
        res = subprocess.run(cmd, check=False, timeout=15)
        if res.returncode != 0:
            # Fallback without forcing libvpx-vp9 decoder.
            subprocess.run(
                ["ffmpeg", "-y", "-hide_banner", "-loglevel", "error", "-i", in_path, "-vf", "fps=2", "-frames:v", str(max_frames), out_pattern],
                check=False, timeout=15,
            )
        for name in sorted(os.listdir(tmp_dir)):
            if name.startswith("frame_") and name.endswith(".png"):
                fpath = os.path.join(tmp_dir, name)
                with open(fpath, "rb") as ff:
                    frames.append(decode_to_rgb_image(ff.read()))
        if not frames:
            first = os.path.join(tmp_dir, "first.png")
            subprocess.run(
                ["ffmpeg", "-y", "-hide_banner", "-loglevel", "error", "-i", in_path, "-frames:v", "1", first],
                check=False, timeout=15,
            )
            if os.path.exists(first):
                with open(first, "rb") as ff:
                    frames.append(decode_to_rgb_image(ff.read()))
    except Exception as exc:
        print(f"[scanner] ffmpeg frame extract failed: {exc}")
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)
    return frames


def scan_nudity(img: Image.Image, threshold: float):
    """Run local NudeNet inference and return the highest-risk explicit detection."""
    tmp_path = None
    try:
        with tempfile.NamedTemporaryFile(suffix=".jpg", delete=False) as tf:
            tmp_path = tf.name
            img.save(tf, format="JPEG", quality=92)
        detections = detector.detect(tmp_path) or []
    finally:
        if tmp_path and os.path.exists(tmp_path):
            try:
                os.remove(tmp_path)
            except OSError:
                pass

    if detections:
        summary = [(d.get("class"), round(float(d.get("score", 0.0)), 3)) for d in detections]
        print(f"[scanner] detections={summary}")

    best = None
    for det in detections:
        cls = det.get("class", "")
        score = float(det.get("score", 0.0))
        if cls in EXPLICIT_NUDITY_CLASSES and score >= threshold:
            if best is None or score > best["confidence"]:
                best = {
                    "safe": False,
                    "category": "nudity",
                    "confidence": round(score, 4),
                    "reason": f"Detected explicit NSFW content ({EXPLICIT_NUDITY_CLASSES[cls]}) locally via NudeNet.",
                }
    return best


def scan_weapon_optional(img: Image.Image, threshold: float):
    """Run optional YOLOv8-style weapon ONNX model if present on disk."""
    if weapon_session is None or weapon_input_name is None:
        return None
    resized = img.resize((640, 640))
    arr = np.asarray(resized, dtype=np.float32) / 255.0
    arr = np.transpose(arr, (2, 0, 1))[np.newaxis, ...]
    outputs = weapon_session.run(None, {weapon_input_name: arr})
    if not outputs:
        return None
    out = np.squeeze(outputs[0])
    # Supports standard YOLOv8 output (4+num_classes, N) or classification vector.
    if out.ndim == 2 and out.shape[0] >= 5:
        class_scores = out[4:, :]
        max_score = float(np.max(class_scores))
        if max_score >= threshold:
            return {
                "safe": False,
                "category": "guns",
                "confidence": round(max_score, 4),
                "reason": "Detected potential weapon/gun locally via weapon ONNX model.",
            }
    elif out.ndim == 1 and out.size > 0:
        max_score = float(np.max(out))
        if max_score >= threshold:
            return {
                "safe": False,
                "category": "guns",
                "confidence": round(max_score, 4),
                "reason": "Detected potential weapon/gun locally via weapon ONNX model.",
            }
    return None


class Handler(BaseHTTPRequestHandler):
    def log_message(self, format, *args):
        print(f"[scanner] {self.address_string()} - {format % args}")

    def _write_json(self, code: int, payload: dict):
        body = json.dumps(payload).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        parsed = urlparse(self.path)
        if parsed.path == "/health":
            self._write_json(
                200,
                {
                    "ok": True,
                    "nudenet": True,
                    "weapon_model": weapon_session is not None,
                },
            )
            return
        self._write_json(404, {"error": "not found"})

    def do_POST(self):
        parsed = urlparse(self.path)
        if parsed.path != "/scan":
            self._write_json(404, {"error": "not found"})
            return

        qs = parse_qs(parsed.query)
        try:
            threshold = float(qs.get("threshold", ["0.60"])[0])
        except ValueError:
            threshold = 0.60

        length = int(self.headers.get("Content-Length", "0"))
        if length <= 0 or length > 8 * 1024 * 1024:
            self._write_json(400, {"error": "invalid content length"})
            return

        raw = self.rfile.read(length)
        content_type = (self.headers.get("Content-Type") or "").lower()
        try:
            frames = []
            if content_type.startswith("video/"):
                ext = ".mp4" if "mp4" in content_type else ".webm"
                frames = extract_video_frames(raw, ext=ext, max_frames=6)
            else:
                frames = [decode_to_rgb_image(raw)]

            for img in frames:
                nudity = scan_nudity(img, threshold)
                if nudity is not None:
                    print(f"[scanner] UNSAFE ({content_type}): {nudity}")
                    self._write_json(200, nudity)
                    return

                weapon = scan_weapon_optional(img, threshold)
                if weapon is not None:
                    print(f"[scanner] UNSAFE ({content_type}): {weapon}")
                    self._write_json(200, weapon)
                    return

            self._write_json(200, {"safe": True, "category": "none", "confidence": 0.0, "reason": ""})
        except Exception as exc:
            traceback.print_exc()
            self._write_json(500, {"error": str(exc)})


if __name__ == "__main__":
    print(f"[scanner] Listening on http://{HOST}:{PORT}")
    ThreadingHTTPServer((HOST, PORT), Handler).serve_forever()
