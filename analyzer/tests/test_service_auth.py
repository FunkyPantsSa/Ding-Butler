import hashlib
import hmac
import http.client
import sys
from concurrent import futures
from pathlib import Path

import grpc
import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from analyzer.auth import ServiceAuthInterceptor
from analyzer.config import AnalyzerConfig
from analyzer.health import start_health_server


def test_service_token_is_scoped_and_can_be_overridden(monkeypatch):
    monkeypatch.delenv("ANALYZER_SERVICE_TOKEN", raising=False)
    monkeypatch.delenv("BFF_SESSION_SECRET", raising=False)
    cfg = AnalyzerConfig()
    assert cfg.service_token == ""
    monkeypatch.setenv("BFF_SESSION_SECRET", "fixture-shared-session-secret")
    assert cfg.service_token == hmac.new(
        b"fixture-shared-session-secret", b"ding-butler/analyzer-service/v1", hashlib.sha256
    ).hexdigest()
    assert cfg.service_token != cfg.model_token
    assert cfg.service_token != "fixture-shared-session-secret"
    monkeypatch.setenv("ANALYZER_SERVICE_TOKEN", "explicit-service-token")
    assert cfg.service_token == "explicit-service-token"


def test_service_listeners_default_to_loopback_and_allow_container_override(monkeypatch):
    monkeypatch.delenv("ANALYZER_GRPC_ADDR", raising=False)
    monkeypatch.delenv("ANALYZER_HTTP_ADDR", raising=False)
    assert AnalyzerConfig().grpc_addr == "127.0.0.1:9092"
    assert AnalyzerConfig().http_addr == "127.0.0.1:8092"
    monkeypatch.setenv("ANALYZER_GRPC_ADDR", "0.0.0.0:9092")
    monkeypatch.setenv("ANALYZER_HTTP_ADDR", "0.0.0.0:8092")
    assert AnalyzerConfig().grpc_addr == "0.0.0.0:9092"
    assert AnalyzerConfig().http_addr == "0.0.0.0:8092"


@pytest.mark.parametrize("configured_token", ["fixture-service-token", ""])
def test_snapshot_requires_service_credential_before_reading_frame(configured_token):
    calls = []

    def snapshot(stream_id):
        calls.append(stream_id)
        return b"fixture-jpeg"

    server = start_health_server("127.0.0.1:0", lambda: {"status": "ok"},
                                snapshot_fn=snapshot, service_token=configured_token)

    def request(path, headers=()):
        connection = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=3)
        try:
            connection.putrequest("GET", path)
            for key, value in headers:
                connection.putheader(key, value)
            connection.endheaders()
            response = connection.getresponse()
            return response.status, response.read(), response.getheader("Cache-Control")
        finally:
            connection.close()

    credential = ("Authorization", "Bearer fixture-service-token")
    try:
        assert request("/healthz")[0] == 200
        for headers in [(), (("Authorization", "Bearer wrong-token"),),
                        (("X-Analyzer-Model-Token", "fixture-service-token"),),
                        (credential, credential)]:
            assert request("/snapshot/cam1", headers)[0] == 401
        assert calls == []
        status, body, cache_control = request("/snapshot/cam1", (credential,))
        if configured_token:
            assert (status, body, cache_control) == (200, b"fixture-jpeg", "no-store")
            assert calls == ["cam1"]
        else:
            assert status == 401
            assert calls == []
    finally:
        server.shutdown()
        server.server_close()


@pytest.mark.parametrize("configured_token", ["fixture-service-token", ""])
def test_grpc_auth_guards_unary_and_streaming_rpcs(configured_token):
    calls = []

    def unary(request, _context):
        calls.append("unary")
        return request

    def stream(request, _context):
        calls.append("stream")
        yield request

    server = grpc.server(futures.ThreadPoolExecutor(max_workers=2),
                         interceptors=(ServiceAuthInterceptor(configured_token),))
    server.add_generic_rpc_handlers((grpc.method_handlers_generic_handler("test.Auth", {
        "Unary": grpc.unary_unary_rpc_method_handler(unary),
        "Stream": grpc.unary_stream_rpc_method_handler(stream),
    }),))
    port = server.add_insecure_port("127.0.0.1:0")
    server.start()
    channel = grpc.insecure_channel(f"127.0.0.1:{port}")
    unary_call = channel.unary_unary("/test.Auth/Unary")
    stream_call = channel.unary_stream("/test.Auth/Stream")
    credential = ("authorization", "Bearer fixture-service-token")
    try:
        for metadata in [(), (("authorization", "Bearer wrong-token"),),
                         (("x-analyzer-model-token", "fixture-service-token"),),
                         (credential, credential)]:
            for rpc in (unary_call, lambda *args, **kwargs: list(stream_call(*args, **kwargs))):
                with pytest.raises(grpc.RpcError) as error:
                    rpc(b"fixture-request", metadata=metadata, timeout=3)
                assert error.value.code() == grpc.StatusCode.UNAUTHENTICATED
        assert calls == []
        if configured_token:
            assert unary_call(b"fixture-request", metadata=(credential,), timeout=3) == b"fixture-request"
            assert list(stream_call(b"fixture-request", metadata=(credential,), timeout=3)) == [b"fixture-request"]
            assert calls == ["unary", "stream"]
        else:
            for rpc in (unary_call, lambda *args, **kwargs: list(stream_call(*args, **kwargs))):
                with pytest.raises(grpc.RpcError) as error:
                    rpc(b"fixture-request", metadata=(credential,), timeout=3)
                assert error.value.code() == grpc.StatusCode.UNAUTHENTICATED
            assert calls == []
    finally:
        channel.close()
        server.stop(0).wait()
