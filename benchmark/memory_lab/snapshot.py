"""Expose one local, immutable evidence snapshot through a read-only MCP tool."""

import json
import sys
from pathlib import Path

from mcp.server.fastmcp import FastMCP
from mcp.types import ToolAnnotations

snapshot = json.loads(Path(sys.argv[1]).read_text())
mcp = FastMCP("SuperSleep evidence snapshot")


@mcp.tool(annotations=ToolAnnotations(readOnlyHint=True))
def list_evidence() -> dict:
    """Return the selected project's current evidence with stable source links."""
    return {"records": snapshot}


if __name__ == "__main__":
    mcp.run(transport="stdio")
