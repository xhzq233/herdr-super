"""Modular, cross-machine-decoupled Lark Gateway & Bridge package for Herdr Super.

Pure Python 3 standard library with zero third-party dependencies.
"""

from __future__ import annotations

from .config import DEFAULTS, load_config

__all__ = [
    "DEFAULTS",
    "load_config",
]
