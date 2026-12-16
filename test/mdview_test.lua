-- Tests for the :MDView plugin with a stub binary and fixture releases.
-- Run from the repo root: nvim --headless -u NONE -l test/mdview_test.lua
-- Each case runs in its own headless nvim, on its own copy of the plugin.

local repo = vim.fn.getcwd()
local tmp = vim.fn.tempname()
vim.fn.mkdir(tmp, "p")
local nvim = vim.v.progpath
local SYS_PATH = "/usr/bin:/bin" -- curl, tar, shasum; no mdview, no go
local URL = "http://127.0.0.1:4321/"
local VERSION = "v0.0.1"
-- How long any wait in a case may take. A wait ends as soon as its condition
-- holds, so this only bounds a run that would fail anyway. It is long because
-- a loaded machine can slow a download or a process exit by many seconds.
local WAIT = 60000

local failed = 0

local function write(path, lines, mode)
  vim.fn.mkdir(vim.fn.fnamemodify(path, ":h"), "p")
  vim.fn.writefile(vim.split(type(lines) == "table" and table.concat(lines, "\n") or lines, "\n"), path)
  if mode then
    vim.uv.fs_chmod(path, tonumber(mode, 8))
  end
end

local function read(path)
  return vim.fn.filereadable(path) == 1 and vim.fn.readfile(path) or {}
end

local function sh(cmd)
  local res = vim.system(cmd, { text = true }):wait()
  assert(res.code == 0, table.concat(cmd, " ") .. ": " .. (res.stderr or ""))
  return res.stdout
end

local function check(name, ok, detail)
  if ok then
    print("ok   " .. name)
  else
    failed = failed + 1
    print("FAIL " .. name .. (detail and ("\n     " .. detail) or ""))
  end
end

local function alive(pid)
  return vim.uv.kill(pid, 0) == 0
end

-- Waits until each pid has exited, and returns whether they all have.
local function gone(...)
  local list = { ... }
  return vim.wait(WAIT, function()
    for _, pid in ipairs(list) do
      if alive(pid) then
        return false
      end
    end
    return true
  end, 20)
end

local function free_port()
  local tcp = vim.uv.new_tcp()
  tcp:bind("127.0.0.1", 0)
  local port = tcp:getsockname().port
  tcp:close()
  return port
end

-- The stub server: logs its args and pid, prints the URL, sleeps.
local stub_dir = tmp .. "/stubs"
write(stub_dir .. "/mdview", {
  "#!/bin/sh",
  'echo "pid=$$ args=$*" >> "$MDVIEW_LOG"',
  "echo " .. URL,
  "exec sleep 600",
}, "755")

-- A stub server that stops by itself with code 0, as on an idle exit. Its URL
-- names its pid, so a new server has a new URL.
local idle_dir = tmp .. "/stubs-idle"
write(idle_dir .. "/mdview", {
  "#!/bin/sh",
  'echo "pid=$$ args=$*" >> "$MDVIEW_LOG"',
  "echo " .. URL .. "?pid=$$",
  "sleep 1",
  "echo 'mdview: no page open for 1s, stopping' >&2",
  "exit 0",
}, "755")

-- A stub server that fails with code 3 and a line on stderr.
local fail_dir = tmp .. "/stubs-fail"
write(fail_dir .. "/mdview", {
  "#!/bin/sh",
  'echo "pid=$$ args=$*" >> "$MDVIEW_LOG"',
  "echo " .. URL,
  "sleep 1",
  "echo boom >&2",
  "exit 3",
}, "755")

-- The stub go: logs its args and "builds" the stub into -o.
local go_dir = tmp .. "/go"
write(go_dir .. "/go", {
  "#!/bin/sh",
  'echo "$*" >> "$GO_LOG"',
  'cp "' .. stub_dir .. '/mdview" "$3"',
}, "755")

-- A release archive holding the stub, and its sum.
local os_name = ({ Darwin = "darwin", Linux = "linux" })[vim.uv.os_uname().sysname]
local arch = ({ x86_64 = "amd64", arm64 = "arm64", aarch64 = "arm64" })[vim.uv.os_uname().machine]
local archive = ("mdview_%s_%s_%s.tar.gz"):format(VERSION, os_name, arch)
write(tmp .. "/pkg/README.md", "mdview")
sh({ "cp", stub_dir .. "/mdview", tmp .. "/pkg/mdview" })
local good = tmp .. "/srv-good/download/" .. VERSION .. "/" .. archive
vim.fn.mkdir(vim.fn.fnamemodify(good, ":h"), "p")
sh({ "tar", "-czf", good, "-C", tmp .. "/pkg", "mdview", "README.md" })
local sum = sh({ "shasum", "-a", "256", good }):match("^(%x+)")

-- The same archive with its last byte changed.
local bad = tmp .. "/srv-bad/download/" .. VERSION .. "/" .. archive
vim.fn.mkdir(vim.fn.fnamemodify(bad, ":h"), "p")
local f = assert(io.open(good, "rb"))
local bytes = f:read("*a")
f:close()
f = assert(io.open(bad, "wb"))
f:write(bytes:sub(1, -2) .. string.char((bytes:byte(-1) + 1) % 256))
f:close()

-- The stub curl: sends the default release_url to $FIXTURE_URL, so build.lua,
-- which always uses the default, downloads from a fixture server.
local curl_dir = tmp .. "/curl"
write(curl_dir .. "/curl", {
  "#!/bin/sh",
  "for a; do",
  "  shift",
  '  case "$a" in https://github.com/SerhatTeker/mdview/releases/*)',
  '    a="$FIXTURE_URL${a#https://github.com/SerhatTeker/mdview/releases}" ;;',
  "  esac",
  '  set -- "$@" "$a"',
  "done",
  'exec /usr/bin/curl "$@"',
}, "755")

-- An old binary, as left by an earlier version of the plugin.
local OLD = { "#!/bin/sh", "echo old" }

local function serve(dir)
  local port = free_port()
  local proc = vim.system({ "python3", "-m", "http.server", "-b", "127.0.0.1", "-d", dir, tostring(port) })
  vim.wait(WAIT, function()
    return vim.system({ "curl", "-s", "-o", "/dev/null", "http://127.0.0.1:" .. port .. "/" }):wait().code == 0
  end, 50)
  return "http://127.0.0.1:" .. port, proc
end

-- Runs body in a headless nvim on a fresh copy of the plugin.
-- Returns the plugin root, the case dir and the logged messages.
local n = 0
local function run_case(opts)
  n = n + 1
  local dir = ("%s/case%d"):format(tmp, n)
  local root = dir .. "/plugin-root"
  vim.fn.mkdir(root, "p")
  sh({ "cp", "-R", repo .. "/lua", repo .. "/plugin", root })
  if opts.build then
    sh({ "cp", repo .. "/build.lua", root })
  end
  if opts.old_bin then
    write(root .. "/bin/mdview", opts.old_bin == true and OLD or opts.old_bin, "755")
  end
  if opts.release then
    write(root .. "/release/VERSION", VERSION)
    write(root .. "/release/SHA256SUMS", sum .. "  " .. archive)
  end
  write(dir .. "/a.md", "# a")
  write(dir .. "/b.md", "# b")
  write(dir .. "/c.lua", "return 1")

  local script = dir .. "/case.lua"
  write(script, {
    "vim.opt.rtp:prepend(" .. vim.inspect(root) .. ")",
    "vim.cmd.runtime('plugin/mdview.lua')",
    "local log = {}",
    "local function out() vim.fn.writefile(log, " .. vim.inspect(dir .. "/messages") .. ") end",
    "vim.ui.open = function(u) table.insert(log, 'open ' .. u) out() return nil, nil end",
    "vim.notify = function(m, l) table.insert(log, 'notify ' .. m .. ' level=' .. tostring(l)) out() end",
    "local function opens() local c = 0 for _, l in ipairs(log) do if l:match('^open') then c = c + 1 end end return c end",
    "local function wait(cond) vim.wait(" .. WAIT .. ", cond, 20) end",
    "vim.cmd.cd(" .. vim.inspect(dir) .. ")",
    opts.setup and ("require('mdview').setup(" .. vim.inspect(opts.setup) .. ")") or "",
    opts.body,
    "out()",
    "vim.cmd('qa!')",
  })

  local res = vim
    .system({ nvim, "--headless", "-u", "NONE", "-S", script }, {
      cwd = dir,
      env = {
        PATH = opts.path or SYS_PATH,
        HOME = dir,
        MDVIEW_LOG = dir .. "/mdview.log",
        GO_LOG = dir .. "/go.log",
        FIXTURE_URL = opts.fixture_url,
      },
      clear_env = true,
      text = true,
    })
    :wait(3 * WAIT)
  if res.code ~= 0 then
    print(res.stdout, res.stderr)
  end
  return root, dir, table.concat(read(dir .. "/messages"), "\n")
end

local function pids(dir)
  local out = {}
  for _, l in ipairs(read(dir .. "/mdview.log")) do
    table.insert(out, tonumber(l:match("pid=(%d+)")))
  end
  return out
end

local stub_path = stub_dir .. ":" .. SYS_PATH

do -- :MDView starts one server, opens the URL, and a second call reuses it
  local _, dir, msgs = run_case({
    path = stub_path,
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return opens() == 1 end)
      vim.cmd("MDView")
      wait(function() return opens() == 2 end)
      local pid = tonumber(vim.fn.readfile(vim.env.MDVIEW_LOG)[1]:match("pid=(%d+)"))
      vim.fn.writefile({ "opens=" .. opens(), vim.uv.kill(pid, 0) == 0 and "alive" or "dead" }, "result")
    ]],
  })
  local p = pids(dir)
  check("one server for two :MDView", #p == 1, vim.inspect(p))
  check("second :MDView keeps the server running", read(dir .. "/result")[2] == "alive")
  local arg = (read(dir .. "/mdview.log")[1] or ""):match("args=(.*)$") or ""
  check("server gets the file path", vim.fn.resolve(arg) == vim.fn.resolve(dir .. "/a.md"), arg)
  check("URL opened twice", read(dir .. "/result")[1] == "opens=2", msgs)
  check("quit stops it", p[1] and gone(p[1]))
end

do -- :MDViewStop stops the buffer's server and the next :MDView starts a new one
  local _, dir, msgs = run_case({
    path = stub_path,
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return opens() == 1 end)
      local pid = tonumber(vim.fn.readfile(vim.env.MDVIEW_LOG)[1]:match("pid=(%d+)"))
      vim.cmd("MDViewStop")
      wait(function() return vim.uv.kill(pid, 0) ~= 0 end)
      local stopped = vim.uv.kill(pid, 0) ~= 0
      vim.wait(200)
      vim.cmd("MDView")
      wait(function() return opens() == 2 end)
      vim.fn.writefile({ stopped and "dead" or "alive" }, "result")
    ]],
  })
  local p = pids(dir)
  check(":MDViewStop kills the server", read(dir .. "/result")[1] == "dead", msgs)
  check(":MDViewStop shows nothing", msgs:match("notify") == nil, msgs)
  check(":MDView after :MDViewStop starts a new server", #p == 2 and p[1] ~= p[2], vim.inspect(p))
end

do -- :MDViewStop with no server says so as info
  local _, dir, msgs = run_case({
    path = stub_path,
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDViewStop")
    ]],
  })
  check(
    ":MDViewStop with no server is info",
    msgs == "notify mdview: no server for this buffer level=" .. vim.log.levels.INFO,
    msgs
  )
  check(":MDViewStop with no server starts nothing", #pids(dir) == 0)
end

do -- a server that exits 0 by itself is cleared with no error
  local _, dir, msgs = run_case({
    path = idle_dir .. ":" .. SYS_PATH,
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return opens() == 1 end)
      local pid = tonumber(vim.fn.readfile(vim.env.MDVIEW_LOG)[1]:match("pid=(%d+)"))
      wait(function() return vim.uv.kill(pid, 0) ~= 0 end)
      vim.wait(300)
      vim.cmd("MDView")
      wait(function() return opens() == 2 end)
    ]],
  })
  local p = pids(dir)
  check("exit 0 shows no error", msgs:match("notify") == nil, msgs)
  check("exit 0 then :MDView starts a new server", #p == 2 and p[1] ~= p[2], vim.inspect(p))
  check(
    "exit 0 then :MDView opens the new URL",
    p[2] ~= nil and msgs:match("open " .. vim.pesc(URL .. "?pid=" .. tostring(p[2]))) ~= nil,
    msgs
  )
end

do -- a server that fails still shows the error with its stderr
  local _, _, msgs = run_case({
    path = fail_dir .. ":" .. SYS_PATH,
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return log[#log] and log[#log]:match("^notify") end)
    ]],
  })
  check(
    "non-zero exit shows the error",
    msgs:match(vim.pesc("notify mdview: server exited with code 3: boom level=" .. vim.log.levels.ERROR)) ~= nil,
    msgs
  )
end

do -- a non-markdown buffer gives an error and starts nothing
  local _, dir, msgs = run_case({
    path = stub_path,
    body = [[
      vim.cmd.edit("c.lua")
      vim.cmd("MDView")
      vim.wait(500)
    ]],
  })
  check("non-markdown buffer errors", msgs:match("not a markdown buffer") ~= nil, msgs)
  check("non-markdown buffer starts nothing", #pids(dir) == 0)
end

do -- :bwipeout stops its server
  local _, dir = run_case({
    path = stub_path,
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return opens() == 1 end)
      local pid = tonumber(vim.fn.readfile(vim.env.MDVIEW_LOG)[1]:match("pid=(%d+)"))
      vim.cmd("bwipeout")
      wait(function() return vim.uv.kill(pid, 0) ~= 0 end)
      vim.fn.writefile({ vim.uv.kill(pid, 0) == 0 and "alive" or "dead" }, "result")
    ]],
  })
  check("bwipeout stops the server", read(dir .. "/result")[1] == "dead")
end

do -- quitting nvim stops every server
  local _, dir = run_case({
    path = stub_path,
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      vim.cmd.edit("b.md")
      vim.cmd("MDView")
      wait(function() return opens() == 2 end)
      out()
      vim.cmd("qa")
    ]],
  })
  local p = pids(dir)
  check("two servers started", #p == 2, vim.inspect(p))
  check("qa stops both", #p == 2 and gone(p[1], p[2]))
end

do -- no binary, no release, no go: the error names the build line
  local _, dir, msgs = run_case({
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return #log > 0 end)
    ]],
  })
  check("missing binary names go build", msgs:match(vim.pesc("go build -o bin/mdview .")) ~= nil, msgs)
  check("missing binary starts nothing", #pids(dir) == 0)
end

do -- a good archive is downloaded, checked, installed and run
  local url, server = serve(tmp .. "/srv-good")
  local root, dir, msgs = run_case({
    release = true,
    setup = { release_url = url },
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return opens() == 1 end)
    ]],
  })
  server:kill("sigterm")
  check("download installs bin/mdview", vim.fn.executable(root .. "/bin/mdview") == 1, msgs)
  check("download runs it", #pids(dir) == 1 and msgs:match("open " .. vim.pesc(URL)) ~= nil, msgs)
  check("download leaves no temp files", vim.fn.isdirectory(root .. "/bin/.download") == 0)
end

do -- a tampered archive is refused and nothing runs
  local url, server = serve(tmp .. "/srv-bad")
  local root, dir, msgs = run_case({
    release = true,
    setup = { release_url = url },
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return log[#log] and log[#log]:match("checksum") end)
    ]],
  })
  server:kill("sigterm")
  check("tampered archive errors", msgs:match("checksum did not match") ~= nil, msgs)
  check("tampered archive deleted", #vim.fn.glob(root .. "/bin/**", true, true) == 0)
  check("tampered archive starts nothing", #pids(dir) == 0)
end

do -- the server is down and go is on PATH: go build runs
  local down = "http://127.0.0.1:" .. free_port()
  local root, dir, msgs = run_case({
    release = true,
    setup = { release_url = down },
    path = go_dir .. ":" .. SYS_PATH,
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return opens() == 1 end)
    ]],
  })
  check("falls back to go build", read(dir .. "/go.log")[1] == "build -o bin/mdview .", msgs)
  check("runs the built binary", #pids(dir) == 1 and vim.fn.executable(root .. "/bin/mdview") == 1, msgs)
end

do -- the server is down and no go: the error names both ways
  local down = "http://127.0.0.1:" .. free_port()
  local _, dir, msgs = run_case({
    release = true,
    setup = { release_url = down },
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return log[#log] and log[#log]:match("no mdview binary") end)
    ]],
  })
  check(
    "error names download and build",
    msgs:match("download of " .. vim.pesc(down)) ~= nil and msgs:match(vim.pesc("go build -o bin/mdview .")) ~= nil,
    msgs
  )
  check("neither way starts nothing", #pids(dir) == 0)
end

-- Runs build.lua in a case dir: with how = "standalone" as
-- `nvim --headless -l <root>/build.lua`, from the case dir and not the plugin
-- root; with how = "lazy" the way lazy.nvim does, loadfile'd and called from
-- inside a coroutine that a scheduled step resumes.
-- Returns the plugin root, the case dir, the exit code and the output.
local function run_build(opts)
  local root, dir = run_case({ release = true, build = true, old_bin = true, body = "" })
  local file = root .. "/build.lua"
  local cmd = { nvim, "--headless", "-u", "NONE", "-l", file }
  if opts.how == "lazy" then
    local script = dir .. "/lazy.lua"
    write(script, {
      "local chunk = assert(loadfile(" .. vim.inspect(file) .. "))",
      "local done, ok, err",
      "local co = coroutine.create(function() ok, err = pcall(chunk) done = true end)",
      "local function step() coroutine.resume(co) if not done then vim.schedule(step) end end",
      "vim.schedule(step)",
      "vim.wait(" .. WAIT .. ", function() return done end, 20)",
      "if not ok then io.stderr:write(tostring(err)) os.exit(1) end",
    })
    cmd = { nvim, "--headless", "-u", "NONE", "-l", script }
  end
  local res = vim
    .system(cmd, {
      cwd = dir,
      env = { PATH = opts.path, HOME = dir, GO_LOG = dir .. "/go.log", FIXTURE_URL = opts.fixture_url },
      clear_env = true,
      text = true,
    })
    :wait(3 * WAIT)
  return root, dir, res.code, (res.stdout or "") .. (res.stderr or "")
end

local stub_bytes = table.concat(read(stub_dir .. "/mdview"), "\n")

for _, how in ipairs({ "standalone", "lazy" }) do -- an old bin/mdview is replaced
  local url, server = serve(tmp .. "/srv-good")
  local root, dir, code, out = run_build({
    how = how,
    path = curl_dir .. ":" .. go_dir .. ":" .. SYS_PATH,
    fixture_url = url,
  })
  server:kill("sigterm")
  local got = table.concat(read(root .. "/bin/mdview"), "\n")
  check("an old bin/mdview is replaced (" .. how .. ")", code == 0 and got == stub_bytes, out)
  check("build.lua install is executable (" .. how .. ")", vim.fn.executable(root .. "/bin/mdview") == 1)
  check("build.lua downloads, no go build (" .. how .. ")", #read(dir .. "/go.log") == 0)
  check("build.lua leaves no temp files (" .. how .. ")", vim.fn.isdirectory(root .. "/bin/.download") == 0)
end

do -- build.lua: download fails and go is on PATH, go build runs
  local down = "http://127.0.0.1:" .. free_port()
  local root, dir, code, out = run_build({
    how = "standalone",
    path = curl_dir .. ":" .. go_dir .. ":" .. SYS_PATH,
    fixture_url = down,
  })
  local got = table.concat(read(root .. "/bin/mdview"), "\n")
  check("build.lua falls back to go build", code == 0 and read(dir .. "/go.log")[1] == "build -o bin/mdview .", out)
  check("build.lua installs the built binary", got == stub_bytes, got)
end

do -- build.lua: a checksum mismatch errors, deletes bin/mdview, no go build
  local url, server = serve(tmp .. "/srv-bad")
  local root, dir, code, out = run_build({
    how = "standalone",
    path = curl_dir .. ":" .. go_dir .. ":" .. SYS_PATH,
    fixture_url = url,
  })
  server:kill("sigterm")
  check("build.lua mismatch errors", code ~= 0 and out:match("checksum did not match") ~= nil, out)
  check("build.lua mismatch leaves no bin/mdview", #vim.fn.glob(root .. "/bin/**", true, true) == 0)
  check("build.lua mismatch runs no go build", #read(dir .. "/go.log") == 0)
end

do -- build.lua: download fails and no go, then :MDView still gets a binary
  local down = "http://127.0.0.1:" .. free_port()
  local root, _, code, out = run_build({
    how = "standalone",
    path = curl_dir .. ":" .. SYS_PATH,
    fixture_url = down,
  })
  check(
    "build.lua with no way errors",
    code ~= 0
      and out:match("Failed to connect to 127%.0%.0%.1 port " .. down:match("%d+$")) ~= nil
      and out:match("go is not on PATH") ~= nil,
    out
  )
  check("build.lua with no way leaves no bin/mdview", vim.fn.filereadable(root .. "/bin/mdview") == 0)

  -- The next :MDView, on that same plugin root, downloads through find().
  local url, server = serve(tmp .. "/srv-good")
  local dir = vim.fn.fnamemodify(root, ":h")
  write(dir .. "/next.lua", {
    "vim.opt.rtp:prepend(" .. vim.inspect(root) .. ")",
    "vim.cmd.runtime('plugin/mdview.lua')",
    "local log = {}",
    "vim.ui.open = function(u) table.insert(log, 'open ' .. u) return nil, nil end",
    "vim.notify = function(m) table.insert(log, 'notify ' .. m) end",
    "require('mdview').setup({ release_url = " .. vim.inspect(url) .. " })",
    "vim.cmd.edit(" .. vim.inspect(dir .. "/a.md") .. ")",
    "vim.cmd('MDView')",
    "vim.wait(" .. WAIT .. ", function() return log[#log] and log[#log]:match('^open') end, 20)",
    "vim.fn.writefile(log, " .. vim.inspect(dir .. "/next-messages") .. ")",
    "vim.cmd('qa!')",
  })
  vim
    .system({ nvim, "--headless", "-u", "NONE", "-S", dir .. "/next.lua" }, {
      cwd = dir,
      env = { PATH = SYS_PATH, HOME = dir, MDVIEW_LOG = dir .. "/mdview.log" },
      clear_env = true,
      text = true,
    })
    :wait(3 * WAIT)
  server:kill("sigterm")
  local msgs = table.concat(read(dir .. "/next-messages"), "\n")
  check("next :MDView downloads through find()", msgs:match("downloading " .. vim.pesc(url)) ~= nil, msgs)
  check("next :MDView runs it", msgs:match("open " .. vim.pesc(URL)) ~= nil, msgs)
  check("next :MDView installs bin/mdview", vim.fn.executable(root .. "/bin/mdview") == 1)
end

do -- find() with an existing bin/mdview returns it with no download
  local down = "http://127.0.0.1:" .. free_port()
  local root, dir, msgs = run_case({
    release = true,
    setup = { release_url = down },
    body = [[
      vim.cmd.edit("a.md")
      vim.cmd("MDView")
      wait(function() return opens() == 1 end)
    ]],
    old_bin = { "#!/bin/sh", 'echo "pid=$$ args=$*" >> "$MDVIEW_LOG"', "echo old-url", "exec sleep 600" },
  })
  check("existing bin/mdview runs", #pids(dir) == 1 and msgs:match("open old%-url") ~= nil, msgs)
  check("existing bin/mdview, no download", msgs:match("downloading") == nil, msgs)
  check("existing bin/mdview kept", read(root .. "/bin/mdview")[3] == "echo old-url")
end

vim.fn.delete(tmp, "rf")
print(failed == 0 and "all passed" or (failed .. " failed"))
os.exit(failed == 0 and 0 or 1)
