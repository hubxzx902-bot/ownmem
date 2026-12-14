// Exercise OpenWiki's packaged custom MCP runtime without invoking a model.
import { pathToFileURL } from "node:url";
import path from "node:path";
const base = pathToFileURL(path.resolve(process.argv[2]) + "/");
const { createConnectorRegistry } = await import(new URL("connectors/registry.js", base));
const result = await createConnectorRegistry()["custom-mcp"].ingest();
if (result.status !== "success") throw new Error(JSON.stringify(result));
console.log(JSON.stringify(result));
