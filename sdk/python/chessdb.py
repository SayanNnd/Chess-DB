"""A small client for the Chess-DB API, using only the standard library.

A client reaches one storage, the one its API key belongs to. The key gives full
access to it, so keep it secret.
"""

import base64
import json
import urllib.error
import urllib.parse
import urllib.request


class ChessDBError(Exception):
    """Any answer other than success.

    /docs lists the codes. If waiting helps, `retry_at` is a time in ISO 8601.
    """

    def __init__(self, status, code, message, retry_at=None):
        super().__init__(f"chessdb: {status}: {message}")
        self.status = status
        self.code = code
        self.retry_at = retry_at


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    # Never carry the key to another host. A redirect becomes an error instead.
    def redirect_request(self, *args):
        return None


def _to_json(value):
    if isinstance(value, (bytes, bytearray)):
        return {"base64": base64.b64encode(value).decode()}
    return value


def _to_value(item):
    return base64.b64decode(item["base64"]) if item.keys() == {"base64"} else item


def _path(name):
    return "files/" + urllib.parse.quote(name, safe="/")


class Client:
    def __init__(self, server, api_key, timeout=180):
        """The server is an address such as http://127.0.0.1:8347."""
        self._base = server.rstrip("/") + "/api/v1/"
        self._key = api_key
        self._timeout = timeout  # a write goes to Lichess and back
        self._opener = urllib.request.build_opener(_NoRedirect)

    def sql(self, text, params=()):
        """Run one or more statements as one transaction.

        Return {"results": [{"columns", "rows", "changes"}], "commit", "games"}.
        """
        body = json.dumps({"sql": text, "params": [_to_json(p) for p in params]}).encode()
        _, data = self._send("POST", "sql", body, "application/json")
        return json.loads(data, object_hook=_to_value)

    def files(self, prefix=""):
        """List the files whose names start with a prefix."""
        _, data = self._send("GET", "files?prefix=" + urllib.parse.quote(prefix, safe=""))
        return json.loads(data)["files"]

    def put(self, name, data, content_type="application/octet-stream", queue=False):
        """Store bytes, or replace them.

        A big file is refused with status 413, unless queue is true: then the
        server sends it over several days. Return True if that is the case.
        """
        status, _ = self._send("PUT", _path(name) + ("?queue=1" if queue else ""), data, content_type)
        return status == 202

    def get(self, name):
        """Return the bytes of a file."""
        return self._send("GET", _path(name))[1]

    def delete(self, name):
        self._send("DELETE", _path(name))

    def _send(self, method, path, body=None, content_type=None):
        headers = {"Authorization": "Bearer " + self._key}
        if content_type:
            headers["Content-Type"] = content_type
        request = urllib.request.Request(self._base + path, body, headers, method=method)
        try:
            with self._opener.open(request, timeout=self._timeout) as response:
                return response.status, response.read()
        except urllib.error.HTTPError as err:
            with err:
                raw = err.read()
            try:
                detail = json.loads(raw)
                message = detail["error"]
            except (ValueError, KeyError, TypeError):
                detail, message = {}, err.reason
            raise ChessDBError(err.code, detail.get("code"), message, detail.get("retryAt")) from None
