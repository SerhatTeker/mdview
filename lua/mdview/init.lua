local binary = require("mdview.binary")

local M = {}

local config = {
  release_url = "https://github.com/SerhatTeker/mdview/releases",
}

-- One server per buffer: servers[buf] = { proc = vim.SystemObj, url = string? }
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

local function stop(buf)
  local s = servers[buf]
  servers[buf] = nil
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
      servers[buf] = nil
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
  vim.api.nvim_create_autocmd("BufWipeout", {
    group = group,
    buffer = buf,
    once = true,
    callback = function()
      stop(buf)
    end,
  })

  binary.find(config, function(exe, find_err)
    if servers[buf] ~= s then
      return -- wiped while we looked for the binary
    end
    if not exe then
      servers[buf] = nil
      err(find_err)
      return
    end
    start(buf, vim.fn.fnamemodify(file, ":p"), exe)
  end)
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
