import "server-only";
import { lookup } from "node:dns/promises";
import { BlockList, isIP } from "node:net";

// A CUSTOM provider's base URL is typed by the user and then fetched by our
// servers (here and in the worker). Without these checks it could point at
// localhost, the VPC, or a cloud metadata endpoint, and the response would be
// shown back to them in an error message.

const PRIVATE = new BlockList();
for (const [net, prefix] of [
  ["0.0.0.0", 8],
  ["10.0.0.0", 8],
  ["100.64.0.0", 10],
  ["127.0.0.0", 8],
  ["169.254.0.0", 16],
  ["172.16.0.0", 12],
  ["192.0.0.0", 24],
  ["192.168.0.0", 16],
  ["198.18.0.0", 15],
  ["224.0.0.0", 4],
  ["240.0.0.0", 4],
] as const) {
  PRIVATE.addSubnet(net, prefix, "ipv4");
}
for (const [net, prefix] of [
  ["::", 128],
  ["::1", 128],
  // Not ::ffff:0:0/96: BlockList applies that rule to every IPv4 address.
  // Mapped addresses are unwrapped to IPv4 in isPrivateAddress instead.
  ["64:ff9b::", 96],
  ["fc00::", 7],
  ["fe80::", 10],
  ["ff00::", 8],
] as const) {
  PRIVATE.addSubnet(net, prefix, "ipv6");
}

export class EndpointError extends Error {}

/** `::ffff:1.2.3.4` and its hex form `::ffff:102:304` → `1.2.3.4`. */
function unmapIpv4(address: string): string {
  const dotted = /^::ffff:(\d+\.\d+\.\d+\.\d+)$/i.exec(address);
  if (dotted) return dotted[1];
  const hex = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/i.exec(address);
  if (hex) {
    const high = parseInt(hex[1], 16);
    const low = parseInt(hex[2], 16);
    return [high >> 8, high & 255, low >> 8, low & 255].join(".");
  }
  return address;
}

function isPrivateAddress(raw: string): boolean {
  const address = unmapIpv4(raw);
  const family = isIP(address);
  if (family === 0) return true;
  return PRIVATE.check(address, family === 4 ? "ipv4" : "ipv6");
}

/**
 * Normalises a user-supplied OpenAI-compatible base URL and refuses anything
 * that is not plain HTTPS to a public address. Returns the URL without a
 * trailing slash.
 */
export async function checkCustomBaseUrl(raw: string): Promise<string> {
  let url: URL;
  try {
    url = new URL(raw.trim());
  } catch {
    throw new EndpointError("The base URL is not a valid URL.");
  }
  if (url.protocol !== "https:") {
    throw new EndpointError("The base URL must start with https://.");
  }
  if (url.username || url.password) {
    throw new EndpointError("Put the key in the key field, not in the URL.");
  }
  if (url.search || url.hash) {
    throw new EndpointError("The base URL cannot have a query string or fragment.");
  }

  const host = url.hostname.replace(/^\[|\]$/g, "");
  let addresses: string[];
  try {
    addresses = isIP(host)
      ? [host]
      : (await lookup(host, { all: true })).map((entry) => entry.address);
  } catch {
    throw new EndpointError(`Could not find ${host}. Check the base URL.`);
  }
  if (addresses.length === 0 || addresses.some(isPrivateAddress)) {
    throw new EndpointError("The base URL must point at a public address.");
  }

  return url.toString().replace(/\/+$/, "");
}
