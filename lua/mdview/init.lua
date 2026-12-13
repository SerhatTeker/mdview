local binary = require("mdview.binary")

local M = {}

local config = {
  release_url = "https://github.com/SerhatTeker/mdview/releases",
}

-- One server per buffer:
-- servers[buf] = { proc = vim.SystemObj?, url = string?, wipe = autocmd id }
local servers = {}

local group = vim.api.nvim_create_augroup("mdview", { clear = true })

local function err(msg)
  vim.notify("mdview: " .. msg, vim.log.levels.ERROR)
end

local function open_url(url)
  local _, open_err = vim.ui.open(url)
  if open_err then
    err(open_err)
  end
end

local function is_markdown(buf)
  local ft = vim.bo[buf].filetype
  if ft == "" then
    ft = vim.filetype.match({ buf = buf }) or ""
  end
  return ft == "markdown"
end

-- forget drops the buffer's entry and its BufWipeout autocmd.
local function forget(buf)
  local s = servers[buf]
  servers[buf] = nil
  if s and s.wipe then
    pcall(vim.api.nvim_del_autocmd, s.wipe)
  end
  return s
end

local function stop(buf)
  local s = forget(buf)
  if s and s.proc then
    s.proc:kill("sigterm")
  end
end

local function start(buf, file, exe)
  local s = servers[buf]
  local line = ""
  local stderr = {}

  s.proc = vim.system({ exe, file }, {
    text = true,
    stdout = function(_, data)
      if not data or s.url then
        return
      end
      line = line .. data
      local first = line:match("^([^\n]*)\n")
      if first then
        s.url = vim.trim(first)
        vim.schedule(function()
          if servers[buf] == s then
            open_url(s.url)
          end
        end)
      end
    end,
    stderr = function(_, data)
      if data then
        table.insert(stderr, data)
      end
    end,
  }, function(res)
    vim.schedule(function()
      -- A server we stopped on purpose is gone from the table already.
      if servers[buf] ~= s then
        return
      end
      forget(buf)
      -- Code 0: the server stopped by itself, as when no page was open for a
      -- while. The next :MDView starts a new one.
      if res.code == 0 then
        return
      end
      local out = vim.trim(table.concat(stderr))
      err(("server exited with code %d%s"):format(res.code, out ~= "" and (": " .. out) or ""))
    end)
  end)
end

function M.setup(opts)
  config = vim.tbl_extend("force", config, opts or {})
end

function M.open()
  local buf = vim.api.nvim_get_current_buf()
  if not is_markdown(buf) then
    err("not a markdown buffer")
    return
  end
  local file = vim.api.nvim_buf_get_name(buf)
  if file == "" or vim.fn.filereadable(file) == 0 then
    err("save the buffer to a file first")
    return
  end

  local s = servers[buf]
  if s then
    -- Already running: open the page again once the URL is known.
    if s.url then
      open_url(s.url)
    end
    return
  end

  s = {}
  servers[buf] = s
  s.wipe = vim.api.nvim_create_autocmd("BufWipeout", {
    group = group,
    buffer = buf,
    once = true,
    callback = function()
      stop(buf)
    end,
  })

  binary.find(config, function(exe, find_err)
    if servers[buf] ~= s then
      return -- wiped or stopped while we looked for the binary
    end
    if not exe then
      forget(buf)
      err(find_err)
      return
    end
    start(buf, vim.fn.fnamemodify(file, ":p"), exe)
  end)
end

-- Stops the current buffer's server.
function M.stop()
  local buf = vim.api.nvim_get_current_buf()
  if not servers[buf] then
    vim.notify("mdview: no server for this buffer", vim.log.levels.INFO)
    return
  end
  stop(buf)
end

vim.api.nvim_create_autocmd("VimLeavePre", {
  group = group,
  callback = function()
    for buf in pairs(servers) do
      stop(buf)
    end
  end,
})

return M
