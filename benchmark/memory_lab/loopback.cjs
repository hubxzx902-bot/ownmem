// The isolated OpenWiki process may contact only the local model gateway.
const net = require("node:net");
const connect = net.Socket.prototype.connect;
net.Socket.prototype.connect = function (...args) {
  const options = Array.isArray(args[0]) ? args[0][0] : args[0];
  if (options.host !== "127.0.0.1" || Number(options.port) !== Number(process.env.LAB_GATEWAY_PORT)) {
    throw new Error("This experiment only permits the fixed loopback gateway");
  }
  return connect.apply(this, args);
};
