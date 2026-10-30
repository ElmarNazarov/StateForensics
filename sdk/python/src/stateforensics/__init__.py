"""Python client for the StateForensics REST API (/v1). Standard library only.

There is deliberately no method that executes a recovery against a live system: the API
has no such endpoint. Plans can only be rehearsed in the isolated lab.
"""

from .client import APIError, Client, Job

__all__ = ["APIError", "Client", "Job"]
__version__ = "0.9.0"
