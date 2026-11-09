// imc console i18n. The console is written in Simplified Chinese; this
// translates rendered text to English in place. Engine from connany's
// admin-i18n.js (MIT); the dictionary is imc's own.
(() => {
  const messages = {
    '总览':'Overview','应用':'Apps','应用名称':'App','事件':'Events','操作记录':'Activity','文档':'Docs','用户管理':'Users','集群':'Cluster','工作台':'Workbench','系统':'System','设置':'Settings','退出登录':'Sign out','打开账号菜单':'Open account menu',
    '账户':'Account','通用':'General','关于':'About','用户':'User','设置分类':'Settings sections','关闭设置':'Close settings','管理你的账号和登录密码。':'Manage your account and password.','账号':'Account','修改密码':'Change password','保存后会退出所有登录会话，请使用新密码重新登录。':'Saving signs you out everywhere; sign in again with the new password.','当前密码':'Current password','新密码':'New password','确认新密码':'Confirm new password','8–256 个字符。':'8–256 characters.','取消':'Cancel','保存密码':'Save password',
    '外观与当前设备偏好设置。':'Appearance and preferences on this device.','主题':'Theme','选择控制台配色。跟随系统会使用操作系统设置。':'Choose the console colors. System follows your OS.','浅色':'Light','深色':'Dark','跟随系统':'System','界面语言':'Language','选择控制台使用的界面语言。':'Choose the console language.',
    'imc · IM 连接服务':'imc · IM connector','把 IM 接到你的 Agent 产品':'Connect IM to your agent products','维持 bot 连接，把消息签名推送到你的 webhook，统一的接口回复、显示正在输入、收发文件。':'Keeps bots connected, pushes signed messages to your webhook, and gives you one API to reply, show typing and send files.',
    '确认操作':'Confirm','确定':'OK','仅显示一次，请立即保存。':'Shown once. Save it now.','复制':'Copy','我已保存':'I saved it','已复制':'Copied','已选中文本，请手动复制':'Text selected, copy it manually','操作已完成':'Done','操作失败，请重试。':'Something went wrong. Try again.','网络异常，请重试。':'Network error. Try again.',
    '一个 IM 连接服务，多个 Agent 产品':'One IM connector, many agent products','扫码接入。':'Scan to connect.','消息直达你的产品。':'Messages straight to your product.','为每个产品创建应用，用户扫码绑定自己的微信 bot，消息签名推送到你的 webhook，一套接口完成回复。':'Create an app per product. Users scan to bind their WeChat bot, messages arrive signed at your webhook, and one API replies.','管理工作台':'Workbench','登录':'Sign in','注册':'Sign up','邮箱':'Email','密码':'Password','确认密码':'Confirm password','至少 8 个字符。':'At least 8 characters.','进入工作台 →':'Enter the workbench →','注册并进入工作台 →':'Sign up and enter →','还没有账号？':'No account yet?','已有账号？':'Have an account?',
    '服务总览':'Overview','IM 接入，从这里开始。':'IM integration starts here.','每个产品一个应用：独立的 API Key、webhook 和 bot。用户扫码绑定，消息推送到你的产品。':'One app per product, with its own API keys, webhook and bots. Users scan to bind; messages go to your product.','已启用应用':'Enabled apps','在线 bot':'Online bots','待投递事件':'Pending events','开始接入':'Get started','从创建应用到收发消息':'From app to messages','创建应用':'Create app','为每个产品（或环境）创建应用，获取它的 API Key。':'Create an app for each product (or environment) and get its API key.','创建第一个应用':'Create your first app','管理应用':'Manage apps','配置 Webhook':'Configure the webhook','填写接收消息的地址，发一条测试事件确认能收到。':'Enter the URL that receives messages and send a test event.','接入产品':'Integrate','产品后端调用扫码接口，用户绑定 bot；收到消息后调用发送接口回复。':'Your backend starts a QR login for the user, then replies through the send API.','查看接入文档':'Read the docs',
    '每个应用对应一个接入 imc 的产品（或环境），拥有独立的 API Key、webhook 和 bot。':'Each app is a product (or environment) using imc, with its own API keys, webhook and bots.','状态':'Status','管理':'Manage','已停用':'Disabled','已启用':'Enabled','未配置':'Not set','暂无应用':'No apps yet','名称':'Name','例如 WeClaw 正式环境':'e.g. WeClaw production','Webhook 地址（可选）':'Webhook URL (optional)','imc 把收到的消息推送到这里。可以稍后在应用详情中填写。':'imc posts incoming messages here. You can set it later.','创建后会生成第一个 API Key，仅显示一次。':'Creating the app issues its first API key, shown once.','创建':'Create','失败':'failed',
    '重命名':'Rename','停用':'Disable','启用':'Enable','停用后此应用的 API Key 都无法调用，它的 bot 停止拉取消息，webhook 暂停投递（事件会保留并稍后重试）。':'While disabled, the app\'s API keys stop working, its bots stop polling, and webhooks pause (events are kept and retried later).',
    'imc 把消息和 bot 状态变化推送到这里':'imc posts messages and bot status changes here','Webhook 地址':'Webhook URL','需在 10 秒内返回 2xx；失败会按 5 秒到 8 小时的间隔重试约 16 小时，同一会话内保持顺序。':'Return 2xx within 10 seconds. Failures are retried for about 16 hours (5 s to 8 h apart), in order within each chat.','保存':'Save','已保存':'Saved','发送测试事件':'Send test event','查看签名密钥':'Show signing secret','轮换签名密钥':'Rotate signing secret','Webhook 签名密钥':'Webhook signing secret','新的签名密钥':'New signing secret','旧密钥立即失效，请马上更新产品后端的配置。':'The old secret stops working now. Update your backend right away.','轮换签名密钥？':'Rotate the signing secret?','旧密钥立即失效，产品更新配置之前收到的 webhook 会验签失败（imc 会重试）。':'The old secret stops working now; webhooks fail verification until your backend is updated (imc retries them).','轮换':'Rotate',
    '新建 API Key':'New API key','名称 / 前缀':'Name / prefix','创建时间（UTC+8）':'Created (UTC+8)','最后使用（UTC+8）':'Last used (UTC+8)','未命名':'Unnamed','已吊销':'Revoked','有效':'Active','吊销':'Revoke','吊销此 API Key？':'Revoke this API key?','这是最后一个有效 API Key，吊销后此应用将无法调用 imc。':'This is the last active key; the app can\'t call imc once it is revoked.','使用此 Key 的请求会立即失败，请确认产品已切换到新 Key。':'Requests with this key fail immediately. Make sure your product uses the new key.','暂无 API Key':'No API keys','轮换方式：新建 API Key，部署到产品后端后，再吊销旧 Key，期间两把 Key 同时有效。':'To rotate: create a new key, deploy it to your backend, then revoke the old one. Both work in between.','备注名（可选）':'Label (optional)','例如 production、staging，便于区分。':'e.g. production or staging.',
    '全部 ↗':'All ↗','最近消息':'Last message','在线':'Online','已失效':'Expired','需要重新扫码':'Needs a rescan','等待接管':'Waiting for a pod','还没有 bot。产品调用扫码接口、用户扫码确认后会显示在这里。':'No bots yet. They appear once your product starts a QR login and a user confirms the scan.','最近事件':'Recent events','时间（UTC+8）':'Time (UTC+8)','类型':'Type','尝试':'Attempts','已投递':'Delivered','待投递':'Pending','重试中':'Retrying','暂无事件':'No events',
    '接入说明':'Integration','完整文档 ↗':'Full docs ↗','在产品后端配置以下环境变量（API Key 和签名密钥只在服务端使用）：':'Set these in your backend (keep the key and secret server-side):','1. 为用户生成绑定二维码，轮询直到':'1. Create a QR login for the user and poll until','2. 在 webhook 收到':'2. When your webhook gets','后回复：':', reply:',
    '危险操作':'Danger zone','删除应用会吊销所有 API Key，断开并删除它的所有 bot，删除事件记录，无法恢复。':'Deleting the app revokes all API keys, disconnects and deletes all its bots, and deletes its events. This cannot be undone.','删除应用':'Delete app','所有 API Key 立即失效，bot 全部断开并删除（用户需要重新扫码），事件记录一并删除，无法恢复。':'All API keys stop working, every bot is disconnected and deleted (users must scan again), and events are deleted. This cannot be undone.','删除':'Delete',
    '你的应用下用户扫码绑定的 bot。断开后 imc 停止拉取，用户需要重新扫码。':'Bots users bound to your apps. Disconnecting stops polling; the user must scan again.','全部应用':'All apps','全部状态':'All statuses','正常':'Active','筛选':'Filter','应用 / Owner':'App / owner','状态 / 拉取节点':'Status / pod','绑定时间（UTC+8）':'Bound (UTC+8)','断开':'Disconnect','断开这个 bot？':'Disconnect this bot?','imc 会停止拉取它的消息，用户需要重新扫码才能恢复。':'imc stops polling it; the user must scan again to restore it.','已断开':'Disconnected','暂无 bot。产品调用扫码接口、用户扫码确认后会显示在这里。':'No bots yet. They appear once your product starts a QR login and a user confirms the scan.',
    '推送到 webhook 的事件（最近 100 条）。失败的事件可以重新投递；同一会话内的事件按顺序投递。':'Events sent to webhooks (latest 100). Failed events can be redelivered; events of one chat are delivered in order.','尝试 / 错误':'Attempts / error','内容':'Payload','重新投递':'Redeliver','立即投递':'Deliver now','已重新排队':'Queued again','事件内容':'Event payload','关闭':'Close',
    '运行记录':'Records','最近 100 条控制台操作，不记录密钥或消息内容。':'The latest 100 console actions. Secrets and message content are never recorded.','最近 100 条控制台操作（所有用户），不记录密钥或消息内容。':'The latest 100 console actions (all users). Secrets and message content are never recorded.','操作人':'Actor','操作':'Action','对象':'Target','暂无操作记录':'No activity yet',
    '接入文档':'Docs','产品后端用应用的 API Key 调用这些接口，并在 webhook 接收事件。':'Your backend calls these with the app\'s API key and receives events on its webhook.',
    '系统管理员可以管理所有用户；普通用户只能管理自己的应用，看不到系统设置。':'Administrators manage every user; members manage only their own apps and don\'t see system settings.','添加用户':'Add user','开放注册':'Open signup','开启后，登录页显示「注册」入口，任何人都可以注册普通用户账号，各自管理自己的应用。':'When on, the sign-in page offers sign-up: anyone can register a member account and manage their own apps.','身份':'Role','最近登录（UTC+8）':'Last sign-in (UTC+8)','当前账号':'You','系统管理员':'Administrator','普通用户':'Member','重置密码':'Reset password','身份已更新':'Role updated','已删除':'Deleted','初始密码':'Initial password','8–256 个字符。请通过安全渠道告知对方，对方可登录后在「设置 → 账户」中修改。':'8–256 characters. Share it securely; they can change it under Settings → Account.','添加':'Add','用户已添加':'User added','8–256 个字符。保存后该用户的所有登录会话都会失效。':'8–256 characters. Saving signs the user out everywhere.','密码已重置':'Password reset','将同时删除该用户的所有应用：API Key、bot（用户需重新扫码）和事件记录，无法恢复。操作记录会保留。':'Also deletes all of this user\'s apps: API keys, bots (users must scan again) and events. This cannot be undone. Activity is kept.','重置':'Reset password for','的密码':'',
    '在线的 imc 节点及各自负责拉取的 bot。每个 bot 只由一个节点拉取；节点下线后约 30 秒内由其他节点接管。':'Live imc pods and the bots each polls. Each bot is polled by one pod; when a pod goes away, another takes over within ~30 s.','在线节点':'Live pods','节点':'Pod','拉取的 bot':'Bots polled','最近心跳':'Last heartbeat','没有在线节点（只运行了 API？检查 IMC_RUN_POLLERS）':'No live pods (API only? Check IMC_RUN_POLLERS)','刚刚':'just now',
    '邮箱或密码不正确。':'Wrong email or password.','登录尝试过多，请在 15 分钟后重试。':'Too many attempts. Try again in 15 minutes.','注册请求过多，请在 15 分钟后重试。':'Too many sign-ups. Try again in 15 minutes.','尝试过多，请在 15 分钟后重试。':'Too many attempts. Try again in 15 minutes.','当前未开放注册，请联系管理员创建账号。':'Sign-up is closed. Ask an administrator for an account.','该邮箱已注册。':'That email is already registered.','邮箱格式不正确。':'Invalid email address.','密码需为 8–256 个字符。':'Passwords must be 8–256 characters.','两次输入的密码不一致。':'The passwords don\'t match.','两次输入的新密码不一致。':'The new passwords don\'t match.','当前密码不正确。':'The current password is wrong.','新密码不能与当前密码相同。':'The new password must differ from the current one.','不能修改自己的身份。':'You can\'t change your own role.','不能删除自己的账号。':'You can\'t delete your own account.','至少需要保留一个系统管理员。':'At least one administrator must remain.','身份不正确。':'Invalid role.','需要系统管理员权限。':'Administrator access required.','请先登录。':'Please sign in.','页面已失效，请刷新后重试。':'This page expired. Refresh and try again.','管理操作必须从本站页面发起。':'Actions must come from this site.','请使用 JSON 请求。':'Use a JSON request.','请求格式不正确。':'Malformed request.','不存在或无权访问。':'Not found or not yours.','服务器错误，请稍后重试。':'Server error. Try again later.','请填写名称。':'Enter a name.','名称过长（最多 100 个字符）。':'Name is too long (max 100 characters).','Webhook 地址必须是 http(s) 链接。':'The webhook URL must be an http(s) URL.',
  };
  // [pattern, English]
  const patterns = [
    [/^(停用|删除|删除用户) (.+)？$/, (_, a, name) => `${{'停用':'Disable','删除':'Delete','删除用户':'Delete user'}[a]} ${name}?`],
    [/^(\d+) 个投递失败 ↗$/, (_, n) => `${n} failed deliveries ↗`],
    [/^最多 (\d+) 个有效 Key，吊销旧 Key 后可新建$/, (_, n) => `Up to ${n} active keys. Revoke one to create another.`],
    [/^每个应用最多 (\d+) 个有效 API Key，请先吊销旧的。$/, (_, n) => `An app can have up to ${n} active API keys. Revoke one first.`],
    [/^已投递 · (\d+) 待投递 · (\d+) 失败$/, (_, p, f) => `delivered · ${p} pending · ${f} failed`],
    [/^待投递 · (\d+) 失败$/, (_, f) => `pending · ${f} failed`],
    [/^正常 · (\d+) 已失效$/, (_, n) => `active · ${n} expired`],
    [/^(\d+) 分钟前$/, (_, n) => `${n} min ago`],
    [/^(\d+) 小时前$/, (_, n) => `${n} h ago`],
    [/^(\d+) 失败$/, (_, n) => `${n} failed`],
    [/^Webhook 正常：HTTP (\d+)，(\d+) ms$/, (_, s, ms) => `Webhook OK: HTTP ${s}, ${ms} ms`],
    [/^Webhook 测试失败：(.*)$/, (_, e) => `Webhook test failed: ${e}`],
    [/^服务器返回了非预期的响应（HTTP (\d+)），请稍后重试或查看服务日志。$/, (_, s) => `Unexpected response (HTTP ${s}). Try again or check the logs.`],
  ];
  function translate(text, language) {
    if (language === 'zh-CN') return text;
    const trimmed = text.trim();
    if (!trimmed) return text;
    let translated = messages[trimmed];
    if (translated === undefined) {
      for (const [pattern, english] of patterns) if (pattern.test(trimmed)) { translated = trimmed.replace(pattern, english); break; }
    }
    return translated === undefined ? text : text.replace(trimmed, translated);
  }
  const languages = ['en', 'zh-CN'];
  const supported = value => languages.includes(value) ? value : null;
  let language = null;
  try { language = supported(localStorage.getItem('imc.language')); } catch {}
  if (!language) language = (navigator.language || '').toLowerCase().startsWith('zh') ? 'zh-CN' : 'en';
  const originals = new WeakMap();
  const attributes = new WeakMap();
  const excluded = 'script,style,code,pre,textarea,[translate="no"]';
  let observer;
  function render() {
    observer?.disconnect();
    document.documentElement.lang = language;
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    while (walker.nextNode()) {
      const node = walker.currentNode;
      if (node.parentElement?.closest(excluded)) continue;
      const previous = originals.get(node);
      const source = previous && node.nodeValue === previous.rendered ? previous.source : node.nodeValue;
      const rendered = translate(source, language);
      if (node.nodeValue !== rendered) node.nodeValue = rendered;
      originals.set(node, { source, rendered });
    }
    document.querySelectorAll('[placeholder],[aria-label]').forEach(element => {
      if (element.closest('[translate="no"]')) return;
      const saved = attributes.get(element) || {};
      for (const name of ['placeholder', 'aria-label']) {
        if (!element.hasAttribute(name)) continue;
        const value = element.getAttribute(name), prior = saved[name];
        const source = prior && value === prior.rendered ? prior.source : value;
        const rendered = translate(source, language);
        if (value !== rendered) element.setAttribute(name, rendered);
        saved[name] = { source, rendered };
      }
      attributes.set(element, saved);
    });
    document.querySelectorAll('[data-language-choice]').forEach(button => button.setAttribute('aria-pressed', String(button.dataset.languageChoice === language)));
    const title = document.querySelector('title');
    if (title) {
      const prior = originals.get(title);
      const source = prior && title.textContent === prior.rendered ? prior.source : title.textContent;
      const parts = source.split(' · ');
      const rendered = [translate(parts[0], language), ...parts.slice(1)].join(' · ');
      title.textContent = rendered; originals.set(title, { source, rendered });
    }
    observer?.observe(document.body, { subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ['placeholder', 'aria-label'] });
  }
  window.ImcI18n = { translate, get language() { return language; } };
  function start() {
    observer = new MutationObserver(render); render();
    document.addEventListener('click', event => {
      const button = event.target.closest?.('[data-language-choice]'); if (!button) return;
      language = supported(button.dataset.languageChoice) || 'en';
      try { localStorage.setItem('imc.language', language); } catch {}
      render();
    });
    window.addEventListener('storage', event => { if (event.key === 'imc.language') { language = supported(event.newValue) || language; render(); } });
  }
  document.documentElement.lang = language;
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start); else start();
})();
