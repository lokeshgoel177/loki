"""Zero-dependency Python SDK and LangGraph tool bridge for Loki agentd."""

from __future__ import annotations

import json
import urllib.request
from dataclasses import dataclass
from typing import Any, Dict, Iterator, Optional


@dataclass
class LokiEvent:
    event: str
    data: Dict[str, Any]


class LokiClient:
    def __init__(self, base_url: str = "http://127.0.0.1:7432", token: Optional[str] = None) -> None:
        self.base_url = base_url.rstrip("/")
        self.token = token

    def _request(self, method: str, path: str, body: Optional[Dict[str, Any]] = None) -> urllib.request.addinfourl:
        data = json.dumps(body).encode("utf-8") if body is not None else None
        headers = {"Content-Type": "application/json"}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        req = urllib.request.Request(f"{self.base_url}{path}", data=data, headers=headers, method=method)
        return urllib.request.urlopen(req)

    def create_session(self, working_dir: str) -> str:
        with self._request("POST", "/threads", {"metadata": {"working_dir": working_dir}}) as resp:
            payload = json.loads(resp.read().decode("utf-8"))
            return str(payload["thread_id"])

    def stream_prompt(
        self,
        session_id: str,
        prompt: str,
        assistant_id: str = "native",
    ) -> Iterator[LokiEvent]:
        with self._request(
            "POST",
            f"/threads/{session_id}/runs/stream",
            {"assistant_id": assistant_id, "input": {"prompt": prompt}},
        ) as resp:
            current_event = "message"
            for raw in resp:
                line = raw.decode("utf-8", errors="replace").rstrip("\r\n")
                if line.startswith("event:"):
                    current_event = line[6:].strip()
                elif line.startswith("data:"):
                    payload = line[5:].strip()
                    if payload == "[DONE]":
                        return
                    try:
                        parsed = json.loads(payload)
                    except Exception:
                        parsed = {"raw": payload}
                    yield LokiEvent(event=current_event, data=parsed)


def call_loki_mcp_tool(mcp_url: str, mcp_token: str, tool_name: str, arguments: Dict[str, Any]) -> Any:
    """Invoke a workspace tool hosted by Loki's local MCP bridge from any Python LangGraph node."""
    payload = json.dumps({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"name": tool_name, "arguments": arguments},
    }).encode("utf-8")
    req = urllib.request.Request(
        mcp_url,
        data=payload,
        headers={"Content-Type": "application/json", "Authorization": f"Bearer {mcp_token}"},
        method="POST",
    )
    with urllib.request.urlopen(req) as resp:
        return json.loads(resp.read().decode("utf-8"))
