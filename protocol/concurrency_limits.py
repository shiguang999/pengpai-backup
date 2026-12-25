"""Bounded concurrency limits for several phones sharing one LAN listener.

The defaults are read once per listener/session/runtime construction. They can
be overridden by the backend environment; invalid or out-of-range values are
clamped so a typo cannot remove the resource bounds. Phone IP/device identity
is never part of these limits: every distinct peer gets the same capacity.
"""
import os

# Physical UDP/KCP peers (phones and computers) served by native_udp_server.
DEFAULT_MAX_PEERS = 16
MIN_MAX_PEERS = 1
MAX_MAX_PEERS = 64

# Logical control streams per peer transport (networking + DFS/file + auth).
DEFAULT_MAX_STREAMS_PER_PEER = 16
MIN_MAX_STREAMS_PER_PEER = 1
MAX_MAX_STREAMS_PER_PEER = 64

# Authenticated DFS/file channels across all phones in one DfsRuntime.
DEFAULT_MAX_DFS_CHANNELS = 32
MIN_MAX_DFS_CHANNELS = 1
MAX_MAX_DFS_CHANNELS = 128


def _bounded_integer(name, default, minimum, maximum):
    raw = os.environ.get(name)
    if raw is None:
        return default
    try:
        value = int(raw.strip(), 10)
    except (TypeError, ValueError):
        return default
    return max(minimum, min(maximum, value))


def max_peers():
    """Concurrent peer transports; ``PENGPAI_MAX_PHONES`` (1..64)."""
    return _bounded_integer("PENGPAI_MAX_PHONES", DEFAULT_MAX_PEERS, MIN_MAX_PEERS, MAX_MAX_PEERS)


def max_streams_per_peer():
    """Logical control streams per peer; ``PENGPAI_MAX_STREAMS_PER_PEER`` (1..64)."""
    return _bounded_integer("PENGPAI_MAX_STREAMS_PER_PEER", DEFAULT_MAX_STREAMS_PER_PEER,
                            MIN_MAX_STREAMS_PER_PEER, MAX_MAX_STREAMS_PER_PEER)


def max_dfs_channels():
    """Authenticated DFS/file channels across all peers; ``PENGPAI_MAX_DFS_CHANNELS`` (1..128)."""
    return _bounded_integer("PENGPAI_MAX_DFS_CHANNELS", DEFAULT_MAX_DFS_CHANNELS,
                            MIN_MAX_DFS_CHANNELS, MAX_MAX_DFS_CHANNELS)
