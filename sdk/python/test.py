"""Run by TestClients against a server with a fake Lichess."""

import os

from chessdb import ChessDBError, Client

db = Client(os.environ["CHESSDB_URL"], os.environ["CHESSDB_API_KEY"])
values = [None, 1, 2**62, 1.5, "Zoë", b"\x00\xff"]
assert db.sql("SELECT ?, ?, ?, ?, ?, ?", values)["results"][0]["rows"] == [values]
assert db.put("py/ä b?.bin", b"\x01\x00\x02") is False
assert db.get("py/ä b?.bin") == b"\x01\x00\x02"
assert [f["name"] for f in db.files("py/")] == ["py/ä b?.bin"]
db.delete("py/ä b?.bin")
try:
    db.get("py/ä b?.bin")
except ChessDBError as err:
    assert err.status == 404
else:
    raise AssertionError("a deleted file is still there")
