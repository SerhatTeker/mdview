-- Finds the mdview binary, in order: <root>/bin/mdview, mdview on PATH,
-- the prebuilt release download, `go build -o bin/mdview .`.
local M = {}

local BUILD = "go build -o bin/mdview ."
-- build.lua runs before setup(), so it downloads from the default release_url.
local RELEASE_URL = "https://github.com/SerhatTeker/mdview/releases"

local root = vim.fn.fnamemodify(debug.getinfo(1, "S").source:sub(2), ":p:h:h:h")
local local_bin = root .. "/bin/mdview"

-- Runs cmd from inside a coroutine and returns its vim.SystemCompleted.
local function run(cmd, opts)
  local co = coroutine.running()
  vim.system(cmd, opts or {}, function(res)
    vim.schedule(function()
      coroutine.resume(co, res)
    end)
  end)
  return coroutine.yield()
end

local function first_line(path)
  if vim.fn.filereadable(path) == 0 then
    return nil
  end
  return vim.trim(vim.fn.readfile(path, "", 1)[1] or "")
end

local function target()
  local u = vim.uv.os_uname()
  local os = ({ Darwin = "darwin", Linux = "linux" })[u.sysname]
  local arch = ({ x86_64 = "amd64", amd64 = "amd64", arm64 = "arm64", aarch64 = "arm64" })[u.machine]
  if not os or not arch then
    return nil, ("no prebuilt binary for %s %s"):format(u.sysname, u.machine)
  end
  return os, arch
end

-- The expected sum comes from the plugin's own committed release/SHA256SUMS,
-- never from the download server.
local function expected_sum(name)
  local path = root .. "/release/SHA256SUMS"
  if vim.fn.filereadable(path) == 0 then
    return nil
  end
  for _, line in ipairs(vim.fn.readfile(path)) do
    local sum, file = line:match("^(%x+)%s+%*?(%S+)%s*$")
    if file == name then
      return sum:lower()
    end
  end
end

local function sha256(path)
  local cmd
  if vim.fn.executable("shasum") == 1 then
    cmd = { "shasum", "-a", "256", path }
  elseif vim.fn.executable("sha256sum") == 1 then
    cmd = { "sha256sum", path }
  else
    return nil, "neither shasum nor sha256sum is on PATH"
  end
  local res = run(cmd, { text = true })
  if res.code ~= 0 then
    return nil, "checksum failed: " .. vim.trim(res.stderr or "")
  end
  local sum = res.stdout:match("^(%x+)")
  if not sum then
    return nil, "checksum failed: no sum in output"
  end
  return sum:lower()
end

-- Returns the path of the installed binary, or nil, an error and whether the
-- error must stop the search (a checksum mismatch never falls back).
local function download(release_url)
  local version = first_line(root .. "/release/VERSION")
  if not version or version == "" then
    return nil, "no release/VERSION"
  end
  local os, arch = target()
  if not os then
    return nil, arch
  end
  local name = ("mdview_%s_%s_%s.tar.gz"):format(version, os, arch)
  local want = expected_sum(name)
  if not want then
    return nil, "release/SHA256SUMS has no line for " .. name
  end
  for _, tool in ipairs({ "curl", "tar" }) do
    if vim.fn.executable(tool) == 0 then
      return nil, tool .. " is not on PATH"
    end
  end

  local tmp = root .. "/bin/.download"
  vim.fn.delete(tmp, "rf")
  vim.fn.mkdir(tmp, "p")
  local archive = tmp .. "/" .. name
  local url = ("%s/download/%s/%s"):format((release_url:gsub("/+$", "")), version, name)

  vim.notify("mdview: downloading " .. url)
  local res = run({ "curl", "-fsSL", "--connect-timeout", "10", "-o", archive, url }, { text = true })
  if res.code ~= 0 then
    vim.fn.delete(tmp, "rf")
    return nil, ("download of %s failed: %s"):format(url, vim.trim(res.stderr or ""))
  end

  local got, sum_err = sha256(archive)
  if got ~= want then
    vim.fn.delete(tmp, "rf")
    if not got then
      return nil, sum_err, true
    end
    return nil,
      ("checksum did not match for %s (want %s, got %s), deleted it"):format(name, want, got),
      true
  end

  res = run({ "tar", "-xzf", archive, "-C", tmp }, { text = true })
  if res.code ~= 0 or vim.fn.filereadable(tmp .. "/mdview") == 0 then
    vim.fn.delete(tmp, "rf")
    return nil, ("%s holds no mdview binary: %s"):format(name, vim.trim(res.stderr or "")), true
  end
  local ok, mv_err = vim.uv.fs_rename(tmp .. "/mdview", local_bin)
  vim.fn.delete(tmp, "rf")
  if not ok then
    return nil, "install failed: " .. mv_err, true
  end
  vim.uv.fs_chmod(local_bin, tonumber("755", 8))
  return local_bin
end

local function build()
  if vim.fn.executable("go") == 0 then
    return nil, "go is not on PATH"
  end
  vim.notify("mdview: running " .. BUILD)
  vim.fn.mkdir(root .. "/bin", "p")
  local res = run({ "go", "build", "-o", "bin/mdview", "." }, { cwd = root, text = true })
  if res.code ~= 0 then
    return nil, ("%s failed: %s"):format(BUILD, vim.trim(res.stderr or ""))
  end
  return local_bin
end

-- Downloads the release binary, or builds it when the download fails and
-- the failure allows a fallback. Returns the binary or nil and an error.
local function fetch(release_url)
  local exe, dl_err, fatal = download(release_url)
  if exe or fatal then
    return exe, dl_err
  end
  local build_err
  exe, build_err = build()
  if exe then
    return exe
  end
  return nil,
    ("no mdview binary. Prebuilt download: %s. Build: %s. Fix the download (release/VERSION and network) or build it with: %s"):format(
      dl_err,
      build_err,
      BUILD
    )
end

local function find(config)
  if vim.fn.executable(local_bin) == 1 then
    return local_bin
  end
  local on_path = vim.fn.exepath("mdview")
  if on_path ~= "" then
    return on_path
  end
  return fetch(config.release_url)
end

-- Replaces bin/mdview with a fresh one, for build.lua. Blocks until done, so
-- it works on its own and inside a caller's coroutine, such as lazy.nvim's
-- build task. Returns the binary, or nil and an error with no bin/mdview left.
function M.install()
  local done, exe, err
  coroutine.wrap(function()
    vim.fn.delete(local_bin)
    local ok
    ok, exe, err = pcall(fetch, RELEASE_URL)
    if not ok then
      exe, err = nil, exe
    end
    done = true
  end)()
  if not vim.wait(10 * 60 * 1000, function()
    return done
  end, 20) then
    exe, err = nil, "timed out"
  end
  if not exe then
    vim.fn.delete(local_bin)
  end
  return exe, err
end

-- Concurrent calls share one search.
local waiting

function M.find(config, cb)
  if waiting then
    table.insert(waiting, cb)
    return
  end
  waiting = { cb }
  coroutine.wrap(function()
    local ok, exe, find_err = pcall(find, config)
    if not ok then
      exe, find_err = nil, exe
    end
    local cbs = waiting
    waiting = nil
    for _, f in ipairs(cbs) do
      f(exe, find_err)
    end
  end)()
end

return M
