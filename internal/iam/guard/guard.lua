-- The guard's one round trip (spec/2026-12-05 TRD - IAM §6.2).
--
-- KEYS[1] session key, KEYS[2] idle key.
-- ARGV[1] access-set prefix, ARGV[2] access code, ARGV[3] idle timeout in ms,
-- ARGV[4] refresh-below in ms: the idle key is rewritten only when it has
-- less than this left, so at most once per (ARGV[3] - ARGV[4]) per session.
--
-- Returns {status, user_id}:
--   0 no session, or one without a positive TTL
--   1 idle key expired
--   2 code not in the user's access set
--   3 allowed
--   4 session without an access set
--
-- The access-set key is derived from the session's value, so it isn't in
-- KEYS: like the session scripts, this assumes a single Redis node.
local uid = redis.call('GET', KEYS[1])
if not uid or uid == '' then return {0, ''} end
local ttl = redis.call('PTTL', KEYS[1])
if ttl <= 0 then return {0, ''} end

local idle = redis.call('PTTL', KEYS[2])
if idle <= 0 then return {1, uid} end

local set = ARGV[1] .. uid
if redis.call('SISMEMBER', set, ARGV[2]) == 0 then
  if redis.call('EXISTS', set) == 0 then return {4, uid} end
  return {2, uid}
end

-- Push the idle key back to the idle timeout, but never past the session,
-- and only when that gains at least (timeout - refresh-below).
local want = tonumber(ARGV[3])
if want > ttl then want = ttl end
if want - idle >= tonumber(ARGV[3]) - tonumber(ARGV[4]) then
  redis.call('PEXPIRE', KEYS[2], want)
end
return {3, uid}
