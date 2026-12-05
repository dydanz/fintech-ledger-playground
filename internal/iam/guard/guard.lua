-- The guard's one round trip (spec/2026-12-05 TRD - IAM §6.2).
--
-- ARGV[1] session key, ARGV[2] idle key, ARGV[3] access-set prefix,
-- ARGV[4] access code, ARGV[5] idle timeout in ms, ARGV[6] refresh-below in
-- ms: the idle key is rewritten only when it has less than this left, so at
-- most once per (ARGV[5] - ARGV[6]) per session.
--
-- Returns {status, user_id}:
--   0 no session, or one without a positive TTL
--   1 idle key expired
--   2 code not in the user's access set
--   3 allowed
--   4 session without an access set
--
-- No key is declared in KEYS: EVAL needs read and write access to every
-- declared key, and the guard's Redis user (docker-compose.yml) may only
-- read sessions and access sets. Redis still checks each command below
-- against that user's key patterns. Like the session scripts, this assumes
-- a single Redis node.
local uid = redis.call('GET', ARGV[1])
if not uid or uid == '' then return {0, ''} end
local ttl = redis.call('PTTL', ARGV[1])
if ttl <= 0 then return {0, ''} end

local idle = redis.call('PTTL', ARGV[2])
if idle <= 0 then return {1, uid} end

local set = ARGV[3] .. uid
if redis.call('SISMEMBER', set, ARGV[4]) == 0 then
  if redis.call('EXISTS', set) == 0 then return {4, uid} end
  return {2, uid}
end

-- Push the idle key back to the idle timeout, but never past the session,
-- and only when that gains at least (timeout - refresh-below).
local want = tonumber(ARGV[5])
if want > ttl then want = ttl end
if want - idle >= tonumber(ARGV[5]) - tonumber(ARGV[6]) then
  redis.call('PEXPIRE', ARGV[2], want)
end
return {3, uid}
