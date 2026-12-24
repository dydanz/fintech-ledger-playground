-- An Application's health is its own status.health (Argo CD's documented
-- customization, removed from the defaults in 1.8): without it the root
-- Application counts a child as Healthy the moment it exists, and its sync
-- waves wait for nothing.
--
-- status.health alone isn't enough. Argo CD leaves a resource that isn't live
-- out of an Application's health ("Missing resources should not affect
-- parent app health", controller/health.go in v3.6), so right after a sync,
-- before its cache has the new Jobs, `migrations` is Healthy and OutOfSync.
-- The end-of-K5 gate on the Mac saw it in both runs: Healthy for a second,
-- and apps-core started 2 to 4 s before the migration Jobs completed. So a
-- child counts as Healthy only once it is also Synced and no sync of it is
-- running; a failed last sync makes it Degraded.
hs = {}
hs.status = "Progressing"
hs.message = ""
if obj.status == nil or obj.status.health == nil then
  return hs
end
hs.status = obj.status.health.status
if obj.status.health.message ~= nil then
  hs.message = obj.status.health.message
end
if hs.status ~= "Healthy" then
  return hs
end
if obj.status.sync == nil or obj.status.sync.status ~= "Synced" then
  hs.status = "Progressing"
  hs.message = "not synced yet"
  return hs
end
local op = obj.status.operationState
if op ~= nil and (op.phase == "Running" or op.phase == "Terminating") then
  hs.status = "Progressing"
  hs.message = "sync " .. op.phase
  return hs
end
if op ~= nil and (op.phase == "Failed" or op.phase == "Error") then
  hs.status = "Degraded"
  hs.message = "last sync " .. op.phase
  if op.message ~= nil then
    hs.message = hs.message .. ": " .. op.message
  end
  return hs
end
return hs
