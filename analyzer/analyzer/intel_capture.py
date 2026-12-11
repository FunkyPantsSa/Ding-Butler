"""Sample Intel VAAPI surfaces before downloading frames for inference."""
from __future__ import annotations

import json
import os
import select
import subprocess
import time
from fractions import Fraction

import cv2
import numpy as np

from analyzer.analysis_resolution import analysis_dimensions


class IntelCapture:
    def __init__(self, source, fps, stop, resolution="original"):
        self.stop = stop
        transport = ["-rtsp_transport", "tcp", "-allowed_media_types", "video", "-timeout", "5000000"]
        raw = subprocess.check_output(
            ["ffprobe", "-v", "error", *transport, "-select_streams", "v:0", "-show_entries",
             "stream=width,height,codec_name,avg_frame_rate", "-of", "json", "-i", source],
            stderr=subprocess.DEVNULL, timeout=7,
        )
        track = json.loads(raw)["streams"][0]
        self.width, self.height = int(track["width"]), int(track["height"])
        if not all(0 < n <= 8192 and n % 2 == 0 for n in (self.width, self.height)):
            raise ValueError("unsupported video dimensions")
        width, height = analysis_dimensions(self.width, self.height, resolution)
        # VAAPI NV12 Chroma samples cover 2×2 pixels.
        width, height = max(2, width & ~1), max(2, height & ~1)
        self.codec = track["codec_name"]
        try:
            self.input_fps = round(float(Fraction(track["avg_frame_rate"])), 2)
        except (KeyError, ValueError, ZeroDivisionError):
            self.input_fps = 0.0
        # The first frame must be independently decodable. Drop intermediate
        # surfaces on the GPU before any full-size transfer or BGR conversion.
        filters = (f"select='if(isnan(prev_selected_t),eq(pict_type,I),gte(t-prev_selected_t,{1/fps:.6f}))',"
                   f"scale_vaapi=w={width}:h={height}:format=nv12,hwdownload,format=nv12")
        self.buffer = np.empty((height * 3 // 2, width), dtype=np.uint8)
        self.proc = subprocess.Popen(
            # Each stream has its own process and VAAPI handles video decoding.
            # Bound the host filter pool and input decoder threads per stream.
            ["ffmpeg", "-nostdin", "-loglevel", "error", "-filter_threads", "1", *transport, "-hwaccel", "vaapi",
             "-hwaccel_device", "/dev/dri/renderD128", "-hwaccel_output_format", "vaapi",
             "-threads", "1", "-i", source, "-map", "0:v:0", "-an", "-vf", filters, "-vsync", "0",
             "-threads", "1", "-pix_fmt", "nv12", "-f", "rawvideo", "pipe:1"],
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, bufsize=0,
        )

    def read(self):
        fd = self.proc.stdout.fileno()
        remaining = memoryview(self.buffer).cast("B")
        deadline = time.monotonic() + 8
        while remaining and not self.stop.is_set():
            if time.monotonic() >= deadline:
                raise TimeoutError("hardware decoder stalled")
            if select.select([fd], [], [], 0.25)[0]:
                n = os.readv(fd, [remaining])
                if not n:
                    raise EOFError("hardware decoder closed")
                remaining = remaining[n:]
        if self.stop.is_set():
            return False, None
        return True, cv2.cvtColor(self.buffer, cv2.COLOR_YUV2BGR_NV12)

    def interrupt(self):
        self.proc.kill()

    def release(self):
        self.interrupt()
        self.proc.stdout.close()
        self.proc.wait()
