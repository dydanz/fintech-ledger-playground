-- An Application's health is its own status.health (Argo CD's documented
-- customization, removed from the defaults in 1.8): without it the root
-- Application counts a child as Healthy the moment it exists, and its sync
-- waves wait for nothing.
hs = {}
hs.status = "Progressing"
hs.message = ""
if obj.status ~= nil and obj.status.health ~= nil then
  hs.status = obj.status.health.status
  if obj.status.health.message ~= nil then
    hs.message = obj.status.health.message
  end
end
return hs
