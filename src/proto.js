'use strict';

/**
 * proto.js loads the Protobuf contracts under proto/ into one shared protobufjs root object.
 * All gateway, farm, shop, bag, and anti-cheat messages are looked up by their fully qualified
 * names (for example gamepb.plantpb.AllLandsReply) so callers never depend on generated code,
 * and every lookup is cached because the farm loop resolves the same message types repeatedly.
 */

const fs = require('node:fs');
const path = require('node:path');
const Long = require('long');
const protobuf = require('protobufjs');

const { CONFIG } = require('./config');

/** Loaded protobuf root, populated once by loadProto(). */
let root = null;
/** Promise shared by concurrent loadProto() callers so the directory is parsed only once. */
let loading = null;
/** Resolved reflection objects keyed by fully qualified protobuf name. */
const typeCache = new Map();

/**
 * Loads every .proto file in the configured proto directory with original field names kept.
 * Imported files such as corepb.proto resolve relative to the importing file.
 */
async function loadProto() {
  if (root) return root;
  if (loading) return loading;
  loading = (async () => {
    const nextRoot = new protobuf.Root();
    const files = fs.readdirSync(CONFIG.paths.protoDir)
      .filter((name) => name.endsWith('.proto'))
      .sort()
      .map((name) => path.join(CONFIG.paths.protoDir, name));
    await nextRoot.load(files, { keepCase: true });
    root = nextRoot;
    return root;
  })();
  try {
    return await loading;
  } catch (error) {
    loading = null;
    throw error;
  }
}

/**
 * Resolves and caches a protobuf type by its fully qualified name.
 * Throws when the proto files have not been loaded or the name does not exist.
 */
function lookup(fullName) {
  if (!root) throw new Error('Proto definitions are not loaded; call loadProto() first');
  let type = typeCache.get(fullName);
  if (!type) {
    type = root.lookupType(fullName);
    typeCache.set(fullName, type);
  }
  return type;
}

/** Encodes a plain object into a Buffer using the named message type. */
function encode(fullName, object) {
  const type = lookup(fullName);
  const error = type.verify(object);
  if (error) throw new Error(`Invalid ${fullName} payload: ${error}`);
  return type.encode(type.create(object)).finish();
}

/**
 * Decodes a Buffer with the named message type into a plain object with Long values preserved.
 * Callers convert int64 fields through util.toNum/toTimeSec rather than relying on JSON output.
 */
function decode(fullName, buffer) {
  return lookup(fullName).toObject(lookup(fullName).decode(buffer), {
    longs: Long,
    enums: Number,
    bytes: Buffer,
    defaults: false,
    arrays: false,
    objects: false,
  });
}

module.exports = { loadProto, lookup, encode, decode };
