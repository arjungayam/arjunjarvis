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
  -- Prefer real content windows over pickers/launchers (Chrome's "Who's
  -- using Chrome?" profile picker is a standard window too).
  local function usable(w)
    if not w or not w:isStandard() then return false end
    local t = (w:title() or ""):lower()
    return not t:find("who's using", 1, true) and not t:find("who’s using", 1, true)
  end
  for _, w in ipairs({ app:focusedWindow(), app:mainWindow() }) do
    if usable(w) then return w end
  end
  for _, w in ipairs(wins) do
    if usable(w) then return w end
  end
  return wins[1]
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

---------------------------------------------------------------------------
-- Browsers
---------------------------------------------------------------------------

-- family: "chromium" browsers accept --new-window and share Chrome's
-- AppleScript dictionary; "safari" has its own; others get keystrokes only.
local BROWSERS = {
  { keys = { "chrome", "google chrome" }, name = "Google Chrome", bundle = "com.google.Chrome", family = "chromium" },
  { keys = { "brave" }, name = "Brave Browser", bundle = "com.brave.Browser", family = "chromium" },
  { keys = { "edge", "microsoft edge" }, name = "Microsoft Edge", bundle = "com.microsoft.edgemac", family = "chromium" },
  { keys = { "arc" }, name = "Arc", bundle = "company.thebrowser.Browser", family = "chromium" },
  { keys = { "comet", "perplexity" }, name = "Comet", bundle = "ai.perplexity.comet", family = "chromium" },
  { keys = { "dia" }, name = "Dia", bundle = "company.thebrowser.dia", family = "chromium" },
  { keys = { "vivaldi" }, name = "Vivaldi", bundle = "com.vivaldi.Vivaldi", family = "chromium" },
  { keys = { "opera" }, name = "Opera", bundle = "com.operasoftware.Opera", family = "chromium" },
  { keys = { "safari" }, name = "Safari", bundle = "com.apple.Safari", family = "safari" },
  { keys = { "firefox" }, name = "Firefox", bundle = "org.mozilla.firefox", family = "other" },
}

-- The system default browser. One we don't know is still usable: URLs and
-- keyboard shortcuts work in any browser, only tab listing needs a family.
local function defaultBrowser()
  local id = hs.urlevent.getDefaultHandler("https") or "com.apple.Safari"
  for _, b in ipairs(BROWSERS) do if id:lower() == b.bundle:lower() then return b end end
  local name = hs.application.nameForBundleID(id) or id
  return { keys = { name:lower() }, name = name, bundle = id, family = "other" }
end

-- Resolve a browser by name, bundle id, or (when nil) the frontmost browser,
-- falling back to the system default browser.
local function resolveBrowser(spec)
  if spec and spec ~= "" then
    local key = spec:lower()
    for _, b in ipairs(BROWSERS) do
      if key == b.bundle:lower() or key == b.name:lower() then return b end
      for _, k in ipairs(b.keys) do if key:find(k, 1, true) then return b end end
    end
    local d = defaultBrowser()
    if key == d.name:lower() or key == d.bundle:lower() then return d end
    error("unknown browser: " .. spec .. " (default browser is " .. d.name .. ")")
  end
  local front = hs.application.frontmostApplication()
  if front then
    for _, b in ipairs(BROWSERS) do if front:bundleID() == b.bundle then return b end end
  end
  return defaultBrowser()
end

-- Facts the assistant should always know, fetched with every command.
function actions.system_info()
  local front = hs.application.frontmostApplication()
  return { default_browser = defaultBrowser().name, frontmost_app = front and front:name() or "" }
end

local function normalizeURL(url)
  if not url:find("^%a[%w+.-]*:") then url = "https://" .. url end
  return url
end

local function windowIDs(app)
  local ids = {}
  if app then for _, w in ipairs(app:allWindows()) do ids[w:id()] = true end end
  return ids
end

local pumpOpenQueue -- defined below; forward-declared for open_url

local function jsString(v) return hs.json.encode({ v }):sub(2, -2) end

local function runJXA(src)
  local ok, result, raw = hs.osascript.javascript(src)
  if not ok then
    local msg = type(raw) == "table" and (raw.NSLocalizedFailureReason or raw.OSAScriptErrorMessageKey or hs.inspect(raw)) or tostring(raw)
    if tostring(msg):find("-1743", 1, true) or tostring(msg):lower():find("not allowed", 1, true) then
      msg = "Hammerspoon is not allowed to control the browser; allow it in System Settings > Privacy & Security > Automation"
    end
    error(msg)
  end
  return result
end

M.openQueue = {}
M.openBusy = false

local function launchWindow(b, url)
  if b.family == "chromium" then
    hs.task.new("/usr/bin/open", nil, { "-na", b.name, "--args", "--new-window", url }):start()
  elseif b.family == "safari" then
    runJXA("const s = Application('Safari'); s.activate(); s.Document({url: " .. jsString(url) .. "}).make();")
  else
    hs.application.launchOrFocusByBundleID(b.bundle)
    after(0.5, function()
      hs.eventtap.keyStroke({ "cmd" }, "n")
      after(0.3, function()
        hs.eventtap.keyStroke({ "cmd" }, "l")
        hs.eventtap.keyStrokes(url)
        hs.eventtap.keyStroke({}, "return")
      end)
    end)
  end
end

pumpOpenQueue = function()
  if M.openBusy or #M.openQueue == 0 then return end
  M.openBusy = true
  local job = table.remove(M.openQueue, 1)
  local before = windowIDs(findApp(job.browser.name))
  local ok, err = pcall(launchWindow, job.browser, job.url)
  if not ok then
    M.log.e("open_url launch failed: " .. tostring(err))
    M.openBusy = false
    return pumpOpenQueue()
  end

  local win
  waitFor(function()
    local app = findApp(job.browser.name)
    if not app then return false end
    for _, w in ipairs(app:allWindows()) do
      if w:isStandard() and not before[w:id()] then win = w; return true end
    end
    return false
  end, 0.1, 10, function(found)
    if not found then
      M.log.w("open_url: no new window for " .. job.url)
    elseif job.screen or job.position then
      local placed, perr = pcall(place, win, job.screen, job.position or "full")
      if not placed then M.log.e("open_url place failed: " .. tostring(perr)) end
    end
    M.openBusy = false
    pumpOpenQueue()
  end)
end

---------------------------------------------------------------------------
-- Native split screen (macOS Split View)
---------------------------------------------------------------------------

local appExists -- defined below

local function axChild(el, title)
  for _, c in ipairs((el and el.AXChildren) or {}) do
    if c.AXTitle == title then return c end
  end
end

-- Press Window > Full Screen Tile > <side> through the accessibility tree.
-- (selectMenuItem can't reach it: the submenu is only populated when open.)
local function pressFullScreenTile(app, side)
  local ax = hs.axuielement.applicationElement(app)
  local winMenu = axChild(ax and ax.AXMenuBar, "Window")
  local tile = axChild(winMenu and winMenu.AXChildren and winMenu.AXChildren[1], "Full Screen Tile")
  if not tile or not tile.AXEnabled then return false, "Full Screen Tile is unavailable for " .. app:name() end
  local item = axChild(tile.AXChildren and tile.AXChildren[1], side)
  if not item then return false, "no '" .. side .. "' menu item" end
  item:performAction("AXPress")
  return true
end

-- While the Split View picker is up, the candidate windows' bounds in the
-- CoreGraphics window list are their thumbnails (accessibility still reports
-- the real frames).
local function thumbnailFrame(win)
  for _, w in ipairs(hs.window.list(true) or {}) do
    if w.kCGWindowNumber == win:id() then
      local b = w.kCGWindowBounds
      return hs.geometry.rect(b.X, b.Y, b.Width, b.Height)
    end
  end
end

-- The picker ignores instantaneous synthetic clicks; send down and up apart.
local function slowClick(pt, done)
  hs.mouse.absolutePosition(pt)
  after(0.15, function()
    hs.eventtap.event.newMouseEvent(hs.eventtap.event.types.leftMouseDown, pt):post()
    after(0.08, function()
      hs.eventtap.event.newMouseEvent(hs.eventtap.event.types.leftMouseUp, pt):post()
      if done then done() end
    end)
  end)
end

-- appExists reports whether an app is running or installed, so requests for
-- apps that don't exist fail immediately instead of in a background timer.
appExists = function(name)
  if findApp(name) then return true end
  for _, dir in ipairs({ "/Applications/", "/System/Applications/", "/System/Applications/Utilities/", os.getenv("HOME") .. "/Applications/" }) do
    if hs.fs.attributes(dir .. name .. ".app") then return true end
  end
  return false
end

-- Find or launch an app and return its usable window via callback.
local function withWindow(spec, cb)
  local name = spec.app or spec.name
  local app = findApp(name)
  local win = app and appWindow(app, spec.title)
  if win then return cb(win) end
  if not hs.application.launchOrFocus(name) then return cb(nil, "could not open " .. tostring(name)) end
  waitFor(function()
    win = appWindow(findApp(name), spec.title)
    return win ~= nil
  end, 0.1, 10, function(ok) cb(ok and win or nil, ok and nil or ("no window for " .. name)) end)
end

local function halves(left, right, screen)
  place(left, screen, "left")
  place(right, screen, "right")
end

-- split_screen puts two windows side by side on one screen. With native
-- (the default) it uses macOS Split View: both windows full screen in their
-- own Space, no menu bar, no Stage Manager strip. Steps:
--   1. leave any existing full screen, move both windows to the screen, and
--      make the left one smaller than the screen (Full Screen Tile silently
--      does nothing for a window that already fills it)
--   2. Window > Full Screen Tile > Left of Screen on the left window
--   3. click the right window's thumbnail in the picker that appears
--   4. verify; if anything failed, fall back to plain halves
function actions.split_screen(args)
  local leftSpec = type(args.left) == "table" and args.left or { app = args.left }
  local rightSpec = type(args.right) == "table" and args.right or { app = args.right }
  if not leftSpec.app or not rightSpec.app then error("split_screen needs left and right apps") end
  for _, spec in ipairs({ leftSpec, rightSpec }) do
    if not appExists(spec.app) then error("no app named " .. spec.app) end
  end
  local native = args.native ~= false

  withWindow(leftSpec, function(lw, lerr)
    if not lw then M.log.e("split_screen: " .. lerr); return end
    withWindow(rightSpec, function(rw, rerr)
      if not rw then M.log.e("split_screen: " .. rerr); return end
      local ok, screen = pcall(resolveScreen, args.screen)
      screen = (ok and screen) or lw:screen()

      local function prepare(nextStep)
        local wasFull = false
        for _, w in ipairs({ lw, rw }) do
          if w:isFullScreen() then w:setFullScreen(false); wasFull = true end
        end
        after(wasFull and 1.2 or 0, function()
          local f = screen:frame()
          rw:moveToScreen(screen, false, true, 0)
          lw:setFrame(hs.geometry.rect(f.x + f.w * 0.1, f.y + f.h * 0.1, f.w * 0.6, f.h * 0.75), 0)
          nextStep()
        end)
      end

      if not native then return prepare(function() halves(lw, rw, screen) end) end

      prepare(function()
        lw:application():activate(true)
        lw:focus()
        after(0.8, function()
          local pressed, why = pressFullScreenTile(lw:application(), "Left of Screen")
          if not pressed then
            M.log.w("split_screen: " .. why .. "; using halves")
            return halves(lw, rw, screen)
          end
          -- Wait for the picker, then find the right window's thumbnail.
          -- Thumbnails animate into place, and a click mid-animation misses
          -- (the left window then just takes the whole screen), so only
          -- accept a position that has held still across two polls.
          local thumb, last
          local started = hs.timer.secondsSinceEpoch()
          waitFor(function()
            if not lw:isFullScreen() then return false end
            local t = thumbnailFrame(rw)
            -- a thumbnail is scaled down, unlike the real window
            if not t or t.w >= rw:frame().w * 0.9 then last = nil; return false end
            local stable = last and math.abs(t.x - last.x) < 1 and math.abs(t.y - last.y) < 1 and math.abs(t.w - last.w) < 1
            last = t
            thumb = t
            return stable and hs.timer.secondsSinceEpoch() - started > 1.0
          end, 0.25, 6, function(found)
            if not found then
              M.log.w("split_screen: picker thumbnail not found; using halves")
              if lw:isFullScreen() then lw:setFullScreen(false) end
              return after(1.2, function() halves(lw, rw, screen) end)
            end
            slowClick(thumb.center, function()
              waitFor(function() return rw:isFullScreen() end, 0.2, 4, function(done)
                if done then return M.log.i("split_screen: done") end
                M.log.w("split_screen: right side did not fill; using halves")
                if lw:isFullScreen() then lw:setFullScreen(false) end
                after(1.2, function() halves(lw, rw, screen) end)
              end)
            end)
          end)
        end)
      end)
    end)
  end)
  return { splitting = true, left = leftSpec.app, right = rightSpec.app, native = native }
end

-- exit_split takes windows out of full screen / Split View: the named app's
-- windows, else the ones on the given screen, else the focused screen's.
function actions.exit_split(args)
  local key = args.app and args.app:lower()
  local screen = not key and (resolveScreen(args.screen) or hs.screen.mainScreen()) or nil
  local out = {}
  for _, w in ipairs(hs.window.allWindows()) do
    local name = w:application() and w:application():name() or ""
    local match = key and name:lower():find(key, 1, true) or (screen and w:screen() and w:screen():id() == screen:id())
    if w:isFullScreen() and match then
      w:setFullScreen(false)
      table.insert(out, name)
    end
  end
  return { exited = out }
end

function actions.open_url(args)
  if not args.url or args.url == "" then error("open_url needs a url") end
  local url = normalizeURL(args.url)
  local b = resolveBrowser(args.browser or args.bundle_id)
  local screen = resolveScreen(args.screen)
  local position = args.position
  local wantsWindow = args.new_window or screen ~= nil or position ~= nil

  if not wantsWindow then
    -- Default: a new tab in the browser's current window.
    if not hs.urlevent.openURLWithBundle(url, b.bundle) then error("could not open " .. url) end
    return { opened = url, browser = b.name, in_new_tab = true }
  end

  -- Open in a NEW window so it can be placed independently (e.g. two sites
  -- side by side). Jobs are queued: "open A left, open B right" arrives as
  -- two back-to-back requests, and if both waited for "a new window" at the
  -- same time they could both claim A. One at a time, each job snapshots the
  -- existing windows, launches, claims the first new window, places it, and
  -- only then starts the next job.
  table.insert(M.openQueue, { browser = b, url = url, screen = screen, position = position })
  local queued = #M.openQueue - 1 + (M.openBusy and 1 or 0)
  pumpOpenQueue()
  return { opened = url, browser = b.name, in_new_window = true,
           placing = (screen ~= nil or position ~= nil), queued_behind = queued }
end

-- Tab commands via the browser's own keyboard shortcuts, so they work in any
-- browser without extra permissions.
local TAB_KEYS = {
  new = { { "cmd" }, "t" },
  close = { { "cmd" }, "w" },
  next = { { "ctrl" }, "tab" },
  previous = { { "ctrl", "shift" }, "tab" },
  reopen = { { "cmd", "shift" }, "t" },
  reload = { { "cmd" }, "r" },
  back = { { "cmd" }, "[" },
  forward = { { "cmd" }, "]" },
  last = { { "cmd" }, "9" },
}

function actions.browser_tab(args)
  local b = resolveBrowser(args.browser)
  local cmd = tostring(args.command or ""):lower()
  local app = findApp(b.name)
  if not app then error(b.name .. " is not running") end
  app:activate(true)
  hs.timer.usleep(150000) -- let activation land before sending keys

  if cmd == "goto" then
    local n = tonumber(args.index)
    if not n or n < 1 or n > 8 then error("goto needs index 1-8 (use command last for the last tab)") end
    hs.eventtap.keyStroke({ "cmd" }, tostring(math.floor(n)))
  elseif TAB_KEYS[cmd] then
    hs.eventtap.keyStroke(TAB_KEYS[cmd][1], TAB_KEYS[cmd][2])
    if cmd == "new" and args.url and args.url ~= "" then
      hs.timer.usleep(150000)
      hs.eventtap.keyStrokes(normalizeURL(args.url))
      hs.eventtap.keyStroke({}, "return")
    end
  else
    error("browser_tab command must be one of: new, close, next, previous, goto, last, reopen, reload, back, forward")
  end
  return { browser = b.name, command = cmd }
end

local JXA_TABS = {
  chromium = [[
    const app = Application(%s); const out = [];
    app.windows().forEach((w, wi) => { const active = w.activeTabIndex();
      w.tabs().forEach((t, ti) => out.push({window: wi + 1, tab: ti + 1, title: t.title(), url: t.url(), active: active === ti + 1})); });
    JSON.stringify(out);]],
  safari = [[
    const app = Application(%s); const out = [];
    app.windows().forEach((w, wi) => { let cur = null; try { cur = w.currentTab().index(); } catch (e) {}
      w.tabs().forEach((t, ti) => out.push({window: wi + 1, tab: ti + 1, title: t.name(), url: t.url(), active: cur === ti + 1})); });
    JSON.stringify(out);]],
}

function actions.list_tabs(args)
  local b = resolveBrowser(args.browser)
  if not JXA_TABS[b.family] then error("listing tabs is not supported for " .. b.name) end
  if not findApp(b.name) then return {} end
  local raw = runJXA(string.format(JXA_TABS[b.family], jsString(b.name)))
  local tabs = hs.json.decode(raw) or {}
  for _, t in ipairs(tabs) do
    if #t.title > 80 then t.title = t.title:sub(1, 77) .. "..." end
    if #t.url > 120 then t.url = t.url:sub(1, 117) .. "..." end
  end
  return tabs
end

-- merge_windows moves every tab of the browser's other windows into its
-- front window. Chromium's scripting can't move tabs between windows, so
-- each tab is reopened by URL in the front window and the emptied windows
-- are closed (pages reload; logins and history are unaffected).
function actions.merge_windows(args)
  local b = resolveBrowser(args.browser)
  if b.family ~= "chromium" and b.family ~= "safari" then error("merging windows is not supported for " .. b.name) end
  if not findApp(b.name) then error(b.name .. " is not running") end
  local moved = runJXA(string.format([[
    const app = Application(%s); const ws = app.windows();
    let n = 0;
    if (ws.length > 1) {
      const target = ws[0];
      for (let i = ws.length - 1; i >= 1; i--) {
        ws[i].tabs().forEach(t => { target.tabs.push(app.Tab({url: t.url()})); n++; });
        ws[i].close();
      }
    }
    String(n);]], jsString(b.name)))
  return { browser = b.name, tabs_moved = tonumber(moved) or 0 }
end

function actions.switch_tab(args)
  local b = resolveBrowser(args.browser)
  local query = tostring(args.query or ""):lower()
  if query == "" then error("switch_tab needs a query (part of the tab title or URL)") end
  local tabs = actions.list_tabs({ browser = b.name })
  for _, t in ipairs(tabs) do
    if t.title:lower():find(query, 1, true) or t.url:lower():find(query, 1, true) then
      local setActive = b.family == "safari"
        and "w.currentTab = w.tabs[%d];"
        or "w.activeTabIndex = %d;"
      runJXA(string.format("const app = Application(%s); const w = app.windows[%d]; " .. setActive ..
        " w.index = 1; app.activate();", jsString(b.name), t.window - 1, b.family == "safari" and t.tab - 1 or t.tab))
      return { switched = t.title, url = t.url }
    end
  end
  error("no tab matching: " .. query)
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
