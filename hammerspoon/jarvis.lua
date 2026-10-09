-- jarvis.lua: a tiny authenticated HTTP bridge that lets the Jarvis Go app
-- drive macOS through Hammerspoon.
--
--   POST http://127.0.0.1:8765/   {"action": "open_app", "args": {...}}
--   Header: X-Jarvis-Token: <contents of ~/.jarvis_token>
--
-- Every response is JSON: {"ok": true, "result": ...} or {"ok": false, "error": "..."}.
--
-- Load it from ~/.hammerspoon/init.lua with:   jarvis = require("jarvis")
-- (assigning to a global keeps the server from being garbage collected).

local M = {}

M.port = 8765
M.log = hs.logger.new("jarvis", "info")

-- Timers for in-flight async work (open_app waiting for its window, leaving
-- fullscreen before a move). Hammerspoon garbage-collects unreferenced timers,
-- which silently cancels them, so every timer lives in this table until done.
M.pending = {}
local pendingSeq = 0

local function keep(timer)
  pendingSeq = pendingSeq + 1
  local id = pendingSeq
  M.pending[id] = timer
  return id
end

local function release(id)
  local t = M.pending[id]
  if t then t:stop() end
  M.pending[id] = nil
end

-- Poll `check` every `interval` seconds until it returns true or `timeout`
-- elapses, then call `done(ok)`.
local function waitFor(check, interval, timeout, done)
  local deadline = hs.timer.secondsSinceEpoch() + timeout
  local id
  id = keep(hs.timer.doEvery(interval, function()
    local ok, res = pcall(check)
    if ok and res then
      release(id); done(true)
    elseif hs.timer.secondsSinceEpoch() > deadline then
      release(id); done(false)
    end
  end))
end

local function after(seconds, fn)
  local id
  id = keep(hs.timer.doAfter(seconds, function()
    M.pending[id] = nil
    fn()
  end))
end

---------------------------------------------------------------------------
-- Auth
---------------------------------------------------------------------------

local function readToken()
  local f = io.open(os.getenv("HOME") .. "/.jarvis_token", "r")
  if not f then return nil end
  local t = f:read("*a")
  f:close()
  t = t and t:gsub("%s+", "") or ""
  if t == "" then return nil end
  return t
end

local function header(headers, name)
  name = name:lower()
  for k, v in pairs(headers or {}) do
    if type(k) == "string" and k:lower() == name then return v end
  end
  return nil
end

---------------------------------------------------------------------------
-- Screens: numbered 1..n left to right by physical position.
---------------------------------------------------------------------------

local function sortedScreens()
  local screens = hs.screen.allScreens()
  table.sort(screens, function(a, b)
    local fa, fb = a:fullFrame(), b:fullFrame()
    if fa.x ~= fb.x then return fa.x < fb.x end
    return fa.y < fb.y
  end)
  return screens
end

local function isBuiltin(s)
  local n = (s:name() or ""):lower()
  return n:find("built-in", 1, true) ~= nil or n:find("color lcd", 1, true) ~= nil
end

local function screenIndex(screen)
  if not screen then return nil end
  for i, s in ipairs(sortedScreens()) do
    if s:id() == screen:id() then return i end
  end
  return nil
end

local function rectTable(r)
  return { x = math.floor(r.x), y = math.floor(r.y), w = math.floor(r.w), h = math.floor(r.h) }
end

-- Resolve a screen spec: number, "left", "right", "main", "laptop",
-- "external", or a case-insensitive substring of the screen name.
-- nil means "the screen the window is already on" (caller decides).
local function resolveScreen(spec)
  if spec == nil or spec == "" then return nil end
  local screens = sortedScreens()
  local n = tonumber(spec)
  if n then
    local s = screens[math.floor(n)]
    if not s then error(string.format("no screen %d (there are %d)", n, #screens)) end
    return s
  end
  local key = tostring(spec):lower()
  if key == "left" or key == "leftmost" then return screens[1] end
  if key == "right" or key == "rightmost" then return screens[#screens] end
  if key == "main" or key == "primary" then return hs.screen.primaryScreen() end
  if key == "laptop" or key == "builtin" or key == "built-in" or key == "internal" then
    for _, s in ipairs(screens) do if isBuiltin(s) then return s end end
    error("no built-in laptop screen is connected")
  end
  if key == "external" or key == "monitor" then
    local main = hs.screen.primaryScreen()
    if not isBuiltin(main) then return main end
    for _, s in ipairs(screens) do if not isBuiltin(s) then return s end end
    error("no external screen is connected")
  end
  for _, s in ipairs(screens) do
    if (s:name() or ""):lower():find(key, 1, true) then return s end
  end
  error("unknown screen: " .. tostring(spec))
end

---------------------------------------------------------------------------
-- Positions as unit rects {x, y, w, h} within a screen's usable frame.
---------------------------------------------------------------------------

local UNITS = {
  full               = { 0, 0, 1, 1 },
  maximize           = { 0, 0, 1, 1 },
  left               = { 0, 0, 0.5, 1 },
  right              = { 0.5, 0, 0.5, 1 },
  top                = { 0, 0, 1, 0.5 },
  bottom             = { 0, 0.5, 1, 0.5 },
  top_left           = { 0, 0, 0.5, 0.5 },
  top_right          = { 0.5, 0, 0.5, 0.5 },
  bottom_left        = { 0, 0.5, 0.5, 0.5 },
  bottom_right       = { 0.5, 0.5, 0.5, 0.5 },
  left_third         = { 0, 0, 1 / 3, 1 },
  center_third       = { 1 / 3, 0, 1 / 3, 1 },
  right_third        = { 2 / 3, 0, 1 / 3, 1 },
  left_two_thirds    = { 0, 0, 2 / 3, 1 },
  right_two_thirds   = { 1 / 3, 0, 2 / 3, 1 },
  center             = { 0.15, 0.1, 0.7, 0.8 },
}

local function positionNames()
  local names = { "fullscreen", "minimize" }
  for k in pairs(UNITS) do table.insert(names, k) end
  table.sort(names)
  return names
end

local function normalizePosition(p)
  if p == nil or p == "" then return nil end
  p = tostring(p):lower():gsub("[%s%-]+", "_")
  local aliases = {
    ["left_half"] = "left", ["right_half"] = "right",
    ["top_half"] = "top", ["bottom_half"] = "bottom",
    ["middle_third"] = "center_third", ["centre"] = "center",
    ["max"] = "full", ["full_screen"] = "fullscreen", ["min"] = "minimize",
  }
  return aliases[p] or p
end

-- Titles can be very long (terminals put the whole command line in them);
-- trim them so results stay compact for the model's context.
local function shortTitle(t)
  t = t or ""
  if #t <= 80 then return t end
  return t:sub(1, 77) .. "..."
end

local function windowInfo(w)
  local app = w:application()
  return {
    id = w:id(),
    app = app and app:name() or "",
    title = shortTitle(w:title()),
    screen = screenIndex(w:screen()),
    frame = rectTable(w:frame()),
    focused = (hs.window.focusedWindow() and hs.window.focusedWindow():id() == w:id()) or false,
    minimized = w:isMinimized(),
    fullscreen = w:isFullScreen(),
  }
end

-- Place a window. Exactly one of `position` or `frame` drives the size;
-- `screen` (resolved) picks the target screen, defaulting to the window's own.
-- Returns the window's previous placement so the caller can "put it back".
local function place(win, screen, position, frame)
  local previous = { screen = screenIndex(win:screen()), frame = rectTable(win:frame()),
                     fullscreen = win:isFullScreen(), minimized = win:isMinimized() }
  position = normalizePosition(position)

  local function apply()
    if win:isMinimized() and position ~= "minimize" then win:unminimize() end
    local target = screen or win:screen()

    if position == "minimize" then
      win:minimize()
    elseif position == "fullscreen" then
      if target:id() ~= win:screen():id() then win:moveToScreen(target, false, true, 0) end
      win:setFullScreen(true)
    elseif frame then
      win:setFrame(hs.geometry.rect(frame.x, frame.y, frame.w, frame.h), 0)
    else
      local u = UNITS[position or "full"]
      if position and not u then error("unknown position: " .. position) end
      if not position then
        -- Screen change only: keep the window's relative placement.
        win:moveToScreen(target, false, true, 0)
        return
      end
      local f = target:frame()
      win:setFrame(hs.geometry.rect(f.x + u[1] * f.w, f.y + u[2] * f.h, u[3] * f.w, u[4] * f.h), 0)
    end
    win:focus()
  end

  if position and position ~= "fullscreen" and position ~= "minimize" and not UNITS[position] then
    error("unknown position: " .. position .. " (valid: " .. table.concat(positionNames(), ", ") .. ")")
  end

  if win:isFullScreen() and position ~= "fullscreen" then
    -- Leaving fullscreen animates; frames set during the animation are ignored.
    win:setFullScreen(false)
    after(0.8, function()
      local ok, err = pcall(apply)
      if not ok then M.log.e("deferred place failed: " .. tostring(err)) end
    end)
  else
    apply()
  end
  return previous
end

---------------------------------------------------------------------------
-- Apps and windows
---------------------------------------------------------------------------

-- Find a running app by exact name, bundle id, or case-insensitive substring
-- ("chrome" finds "Google Chrome").
local function findApp(name)
  if not name or name == "" then return nil end
  local ok, app = pcall(hs.application.get, name)
  if ok and app then return app end
  local key = name:lower()
  for _, a in ipairs(hs.application.runningApplications()) do
    local n = (a:name() or ""):lower()
    if n == key then return a end
  end
  for _, a in ipairs(hs.application.runningApplications()) do
    local n = (a:name() or ""):lower()
    if a:kind() == 1 and n:find(key, 1, true) then return a end
  end
  return nil
end

local function appWindow(app, title)
  if not app then return nil end
  local wins = {}
  for _, w in ipairs(app:allWindows()) do
    if w:isStandard() then table.insert(wins, w) end
  end
  if title and title ~= "" then
    local key = title:lower()
    for _, w in ipairs(wins) do
      if (w:title() or ""):lower():find(key, 1, true) then return w end
    end
    return nil
  end
  return app:focusedWindow() or app:mainWindow() or wins[1]
end

local function requireApp(name)
  local app = findApp(name)
  if not app then error("app is not running: " .. tostring(name)) end
  return app
end

---------------------------------------------------------------------------
-- Actions. Each takes the decoded args table and returns a JSON-able result.
---------------------------------------------------------------------------

local actions = {}

function actions.list_screens()
  local out = {}
  local primary = hs.screen.primaryScreen()
  local focused = hs.screen.mainScreen()
  for i, s in ipairs(sortedScreens()) do
    table.insert(out, {
      index = i,
      name = s:name() or "",
      id = s:id(),
      primary = s:id() == primary:id(),
      focused = focused ~= nil and s:id() == focused:id(),
      builtin = isBuiltin(s),
      frame = rectTable(s:frame()),
    })
  end
  return out
end

function actions.list_windows(args)
  local out = {}
  local key = args.app and args.app:lower() or nil
  for _, w in ipairs(hs.window.orderedWindows()) do
    if w:isStandard() then
      local info = windowInfo(w)
      if not key or info.app:lower():find(key, 1, true) then table.insert(out, info) end
    end
  end
  return out
end

function actions.open_app(args)
  local name = args.name or args.app
  if not name or name == "" then error("open_app needs a name") end
  local screen = resolveScreen(args.screen)
  local position = args.position

  local launched
  if name:find("%.") and not name:find(" ") then
    launched = hs.application.launchOrFocusByBundleID(name)
  else
    launched = hs.application.launchOrFocus(name)
  end
  if not launched then error("could not launch " .. name) end

  if not screen and not position then return { launched = name } end

  -- Apps take a moment to create their first window. Respond immediately and
  -- place the window once it exists (up to 10s).
  local win
  waitFor(function()
    win = appWindow(findApp(name))
    return win ~= nil
  end, 0.1, 10, function(ok)
    if not ok then
      M.log.w("open_app: no window for " .. name .. " after 10s")
      return
    end
    local placed, err = pcall(place, win, screen, position or "full")
    if not placed then M.log.e("open_app place failed: " .. tostring(err)) end
  end)
  return { launched = name, placing = true, screen = screenIndex(screen), position = position }
end

function actions.move_window(args)
  local win
  if args.app and args.app ~= "" then
    win = appWindow(requireApp(args.app), args.title)
  else
    win = hs.window.focusedWindow()
  end
  if not win then error("no matching window") end
  local screen = resolveScreen(args.screen)
  if not screen and not args.position and not args.frame then
    error("move_window needs screen, position, or frame")
  end
  local previous = place(win, screen, args.position, args.frame)
  return { moved = windowInfo(win), previous = previous }
end

function actions.open_url(args)
  if not args.url or args.url == "" then error("open_url needs a url") end
  local url = args.url
  if not url:find("^%a[%w+.-]*:") then url = "https://" .. url end
  local ok
  if args.bundle_id and args.bundle_id ~= "" then
    ok = hs.urlevent.openURLWithBundle(url, args.bundle_id)
  else
    ok = hs.urlevent.openURL(url)
  end
  if not ok then error("could not open " .. url) end
  return { opened = url }
end

function actions.focus_app(args)
  local app = findApp(args.name or args.app)
  if app then
    app:activate(true)
  elseif not hs.application.launchOrFocus(args.name or args.app or "") then
    error("could not focus " .. tostring(args.name or args.app))
  end
  return { focused = args.name or args.app }
end

function actions.hide_app(args)
  local app = requireApp(args.name or args.app)
  app:hide()
  return { hidden = app:name() }
end

function actions.quit_app(args)
  local app = requireApp(args.name or args.app)
  app:kill()
  return { quit = app:name() }
end

function actions.set_volume(args)
  local dev = hs.audiodevice.defaultOutputDevice()
  if not dev then error("no output device") end
  local current = dev:volume() or 0
  local level
  if args.level ~= nil then
    level = tonumber(args.level)
  elseif args.delta ~= nil then
    level = current + tonumber(args.delta)
  else
    error("set_volume needs level or delta")
  end
  level = math.max(0, math.min(100, level))
  dev:setVolume(level)
  if level > 0 and dev:muted() then dev:setMuted(false) end
  return { previous = math.floor(current + 0.5), volume = math.floor(level + 0.5) }
end

local MEDIA_KEYS = { playpause = "PLAY", play = "PLAY", pause = "PLAY",
                     next = "NEXT", previous = "PREVIOUS", mute = "MUTE" }

function actions.media(args)
  local key = MEDIA_KEYS[tostring(args.command or args.key or ""):lower()]
  if not key then error("media command must be playpause, next, previous, or mute") end
  hs.eventtap.event.newSystemKeyEvent(key, true):post()
  hs.eventtap.event.newSystemKeyEvent(key, false):post()
  return { sent = key }
end

---------------------------------------------------------------------------
-- HTTP server
---------------------------------------------------------------------------

local JSON_HEADERS = { ["Content-Type"] = "application/json" }

local function reply(code, tbl)
  return hs.json.encode(tbl), code, JSON_HEADERS
end

local function handle(method, path, headers, body)
  if method ~= "POST" then return reply(405, { ok = false, error = "POST only" }) end

  local token = readToken()
  if not token then
    return reply(500, { ok = false, error = "~/.jarvis_token is missing or empty" })
  end
  if header(headers, "X-Jarvis-Token") ~= token then
    return reply(401, { ok = false, error = "bad token" })
  end

  local okDecode, req = pcall(hs.json.decode, body or "")
  if not okDecode or type(req) ~= "table" or type(req.action) ~= "string" then
    return reply(400, { ok = false, error = "body must be JSON {action, args}" })
  end
  local fn = actions[req.action]
  if not fn then return reply(404, { ok = false, error = "unknown action: " .. req.action }) end

  local args = type(req.args) == "table" and req.args or {}
  local ok, result = xpcall(fn, function(e)
    -- Strip "file:line:" prefixes so errors read cleanly when spoken back.
    return (tostring(e):gsub("^[^:]*:%d+: ", ""))
  end, args)
  if not ok then
    M.log.w(req.action .. " failed: " .. result)
    return reply(200, { ok = false, error = result })
  end
  M.log.i(req.action .. " ok")
  return reply(200, { ok = true, result = result == nil and {} or result })
end

function M.start()
  if M.server then M.server:stop() end
  M.server = hs.httpserver.new(false, false)
  M.server:setInterface("localhost") -- never reachable from the network
  M.server:setPort(M.port)
  M.server:setCallback(function(method, path, headers, body)
    local ok, b, code, h = pcall(handle, method, path, headers, body)
    if not ok then return reply(500, { ok = false, error = tostring(b) }) end
    return b, code, h
  end)
  M.server:start()
  M.log.i("listening on 127.0.0.1:" .. M.port)
  if not readToken() then
    hs.alert.show("Jarvis: create ~/.jarvis_token first")
  end
end

M.start()
return M
