"""Minimal Chess-DB client using only the standard library."""

import json
import urllib.error
import urllib.parse
import urllib.request


class ChessDBError(Exception):
    """Any non-success response. `status` is the HTTP status code."""

    def __init__(self, status, message):
        super().__init__(f"chessdb: {status}: {message}")
        self.status = status


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    # Never carry the token to another host; a 3xx surfaces as an error instead.
    def redirect_request(self, *args):
        return None


class Client:
    def __init__(self, base_url, token, timeout=30):
        self._base = base_url.rstrip("/")
        self._token = token
        self._timeout = timeout
        self._opener = urllib.request.build_opener(_NoRedirect)

    def put(self, key, value, content_type="application/octet-stream"):
        """Store bytes. Return True if created, False if replaced."""
        status, _, _ = self._send("PUT", key, value, {"Content-Type": content_type})
        return status == 201

    def get(self, key):
        """Return (bytes, content type)."""
        _, value, content_type = self._send("GET", key)
        return value, content_type

    def delete(self, key):
        self._send("DELETE", key)

    def _send(self, method, key, body=None, headers=None):
        request = urllib.request.Request(
            f"{self._base}/v1/keys/{urllib.parse.quote(key, safe='')}",
            data=body,
            method=method,
            headers={**(headers or {}), "Authorization": f"Bearer {self._token}"},
        )
        try:
            with self._opener.open(request, timeout=self._timeout) as response:
                return response.status, response.read(), response.headers.get("Content-Type", "")
        except urllib.error.HTTPError as error:
            with error:
                try:
                    message = json.load(error)["error"]
                except (ValueError, KeyError, TypeError):
                    message = error.reason
            raise ChessDBError(error.code, message) from None
