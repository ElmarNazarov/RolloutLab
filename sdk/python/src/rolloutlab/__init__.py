"""Typed client for the RolloutLab API. Job state and verdict are separate; only a passing gate
means the tested scope passed. Nothing here can deploy."""

from .client import TERMINAL_STATES, Client, RolloutLabError

__all__ = ["TERMINAL_STATES", "Client", "RolloutLabError"]
__version__ = "0.1.0"
