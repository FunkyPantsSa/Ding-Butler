import logging

from analyzer.models.audio import AudioListener, SR


def test_audio_source_requires_fresh_pcm_and_reconnect_clears_readiness(monkeypatch):
    class Model:
        def infer(self, _):
            raise AssertionError("silence must not require a classified sound")

    listener = AudioListener("rtsp://camera", Model(), lambda _: None)
    monkeypatch.setattr(listener, "is_alive", lambda: True)
    now = [100.0]
    monkeypatch.setattr("analyzer.models.audio.time.monotonic", lambda: now[0])
    assert not listener.source_available

    class Output:
        reads = 0

        def read(self, _):
            self.reads += 1
            if self.reads == 1:
                return bytes(int(listener.hop * SR) * 2)
            assert listener.source_available  # decoded silence establishes readiness
            now[0] += 4
            assert not listener.source_available  # a stalled audio track is unavailable
            listener._stop_event.set()
            return b""

        def close(self):
            pass

    class Process:
        stdout = Output()

        def kill(self):
            pass

        def wait(self, timeout):
            pass

    monkeypatch.setattr("analyzer.models.audio.subprocess.Popen", lambda *_, **__: Process())
    listener.run()
    assert not listener.source_available
    assert listener._last_pcm_at == 0


def test_audio_failure_log_hides_exception_text_and_reports_recovery(monkeypatch, caplog):
    from analyzer.models import audio

    private_source = "rtsp://test-user:test-private-password@camera/?token=test-private-token"
    listener = AudioListener(private_source, object(), lambda _: None)
    monkeypatch.setattr(listener._stop_event, "wait", lambda _: False)

    class BrokenOutput:
        def read(self, _):
            raise RuntimeError(f"failed to decode {private_source}")

        def close(self):
            pass

    class HealthyOutput:
        reads = 0

        def read(self, _):
            self.reads += 1
            if self.reads == 1:
                return bytes(int(listener.hop * SR) * 2)
            listener._stop_event.set()
            return b""

        def close(self):
            pass

    class Process:
        def __init__(self, stdout):
            self.stdout = stdout

        def kill(self):
            pass

        def wait(self, timeout):
            pass

    launched = []

    def popen(*_, **__):
        stdout = HealthyOutput() if len(launched) == 2 else BrokenOutput()
        process = Process(stdout)
        launched.append(process)
        return process

    monkeypatch.setattr(audio.subprocess, "Popen", popen)
    with caplog.at_level(logging.INFO, logger="analyzer.audio"):
        listener.run()

    assert len(launched) == 3
    assert len(caplog.records) == 2
    assert "status=failed" in caplog.messages[0]
    assert "reason=RuntimeError" in caplog.messages[0]
    assert "status=recovered" in caplog.messages[1]
    assert "failures=2" in caplog.messages[1]
    assert private_source not in caplog.text
    assert "test-private-password" not in caplog.text
    assert "test-private-token" not in caplog.text
    assert "Traceback" not in caplog.text
