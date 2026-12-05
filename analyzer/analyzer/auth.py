from __future__ import annotations

import hmac

import grpc


def authorized_service(values: list[str], token: str) -> bool:
    """Require a single service credential; never accept an empty configuration."""
    return bool(token) and len(values) == 1 and hmac.compare_digest(
        values[0].encode("utf-8"), ("Bearer " + token).encode("utf-8")
    )


class ServiceAuthInterceptor(grpc.ServerInterceptor):
    def __init__(self, token: str) -> None:
        self.token = token

    def intercept_service(self, continuation, handler_call_details):
        handler = continuation(handler_call_details)
        if handler is None:
            return None
        values = [value for key, value in handler_call_details.invocation_metadata if key == "authorization"]
        if authorized_service(values, self.token):
            return handler

        def deny(_request, context):
            context.abort(grpc.StatusCode.UNAUTHENTICATED, "service authentication required")

        factory = {
            (False, False): grpc.unary_unary_rpc_method_handler,
            (False, True): grpc.unary_stream_rpc_method_handler,
            (True, False): grpc.stream_unary_rpc_method_handler,
            (True, True): grpc.stream_stream_rpc_method_handler,
        }[(handler.request_streaming, handler.response_streaming)]
        return factory(deny, request_deserializer=handler.request_deserializer,
                       response_serializer=handler.response_serializer)
