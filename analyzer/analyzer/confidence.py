from __future__ import annotations

import json
import math
from numbers import Real
from typing import Any

DEFAULT_CONFIDENCE_THRESHOLD = 0.5


def confidence_threshold(value: Any) -> float:
    """Accept a finite numeric threshold in [0, 1], otherwise use the default."""
    if isinstance(value, bool) or not isinstance(value, Real):
        return DEFAULT_CONFIDENCE_THRESHOLD
    try:
        value = float(value)
    except (OverflowError, ValueError):
        return DEFAULT_CONFIDENCE_THRESHOLD
    if not math.isfinite(value) or not 0.0 <= value <= 1.0:
        return DEFAULT_CONFIDENCE_THRESHOLD
    return value


def threshold_from_config(raw: Any) -> float:
    try:
        config = json.loads(raw) if raw else {}
    except (TypeError, ValueError, UnicodeDecodeError):
        config = {}
    if not isinstance(config, dict):
        return DEFAULT_CONFIDENCE_THRESHOLD
    return confidence_threshold(config.get("confidence_threshold"))


def meets_confidence(value: Any, threshold: float) -> bool:
    """Validate the event score as well as the inclusive threshold boundary."""
    return (
        not isinstance(value, bool)
        and isinstance(value, Real)
        and math.isfinite(value)
        and threshold <= value <= 1.0
    )
