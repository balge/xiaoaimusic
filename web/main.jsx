import React, { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  AudioLines,
  Search,
  Play,
  Pause,
  SkipBack,
  SkipForward,
  Speaker,
  ListMusic,
  Radio,
  History,
  SlidersHorizontal,
  Volume2,
  Plus,
  Square,
  LogOut,
  Music2,
  Trash2,
  CircleCheck,
  Disc3,
  Headphones,
  Mic,
  QrCode,
} from "lucide-react";
import "./style.css";
const menu = [
  ["点歌", Disc3],
  ["队列", ListMusic],
  ["音箱", Speaker],
  ["音源", Radio],
  ["记录", History],
  ["设置", SlidersHorizontal],
];
const names = {
  local: "本地",
  kg: "酷狗",
  kw: "酷我",
  wy: "网易云",
  mg: "咪咕",
  tx: "QQ 音乐",
};
async function api(action, props = {}) {
  const r = await fetch("/api", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ action, ...props }),
  });
  const x = await r.json();
  if (!r.ok) throw Error(x.error || "操作未完成");
  return x;
}
const Brand = () => (
  <div className="brand">
    <AudioLines size={29} strokeWidth={2.6} />
    小爱播放
  </div>
);
function Album({ playing }) {
  return (
    <div className={"disc " + (playing ? "spin" : "")}>
      <div>
        <AudioLines size={32} />
      </div>
    </div>
  );
}
function App() {
  const [auth, setAuth] = useState(),
    [error, err] = useState("");
  useEffect(() => {
    api("auth")
      .then(setAuth)
      .catch(() => err("无法连接服务"));
  }, []);
  if (auth?.valid)
    return (
      <Home
        logout={() => {
          api("logout");
          setAuth({ valid: false });
        }}
      />
    );
  return (
    <main className="entry">
      <section className="gate">
        <aside>
          <Brand />
          <Album />
        </aside>
        <form
          onSubmit={async (e) => {
            e.preventDefault();
            try {
              setAuth(
                await api("login", Object.fromEntries(new FormData(e.target))),
              );
            } catch (x) {
              err(x.message);
            }
          }}
        >
          <h1>{auth?.setup ? "设置管理员密码" : "欢迎回来"}</h1>
          <p>
            {auth?.setup
              ? "在容器启动日志中查看首次设置码。"
              : "登录后管理你的家庭音箱。"}
          </p>
          {auth?.setup && (
            <input required name="code" placeholder="首次设置码" />
          )}
          <input
            type="password"
            name="password"
            placeholder={auth?.setup ? "密码，至少 8 位" : "管理员密码"}
            required
            minLength={8}
            autoComplete={auth?.setup ? "new-password" : "current-password"}
          />
          <button className="primary" disabled={!auth}>
            {auth?.setup ? "开始使用" : "登录"}
          </button>
          {error && <p role="alert">{error}</p>}
        </form>
      </section>
    </main>
  );
}
function Home({ logout }) {
  const [s, state] = useState(),
    [tab, go] = useState(0),
    [device, choose] = useState("local"),
    [results, setResults] = useState([]),
    [pending, busy] = useState(false),
    [importing, setImporting] = useState(false),
    [toast, tip] = useState(""),
    [blocked, block] = useState(false);
  const audio = useRef(),
    timer = useRef(),
    latest = useRef(0);
  function notify(msg) {
    tip(msg);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => tip(""), 4000);
  }
  async function sync() {
    let n = ++latest.current;
    try {
      const data = await api("state");
      if (n === latest.current) state(data);
      return data;
    } catch (e) {
      if (e.message === "请登录") logout();
      else notify("连接中断，正在重试");
    }
  }
  async function run(action, extra = {}, message) {
    try {
      await api(action, { device: d.id, ...extra });
      const snapshot = await sync();
      if (action === "mode") {
        const saved = snapshot?.devices.find(
          (item) => item.id === extra.device,
        );
        if (!saved || saved.mode !== extra.value) {
          notify("未确认模式变更，请刷新检查");
          return false;
        }
        notify(
          saved.name +
            " · 已保存为" +
            { take: "接管", observe: "观察", off: "未启用" }[saved.mode],
        );
      } else if (message) notify(message);
      return true;
    } catch (e) {
      notify(e.message);
      return false;
    }
  }
  async function search(query) {
    busy(true);
    try {
      setResults(await api("search", { query }));
    } catch (e) {
      notify(e.message);
    } finally {
      busy(false);
    }
  }
  useEffect(() => {
    sync();
    search("");
    let i = setInterval(sync, 1400);
    return () => clearInterval(i);
  }, []);
  const d = s?.devices.find((x) => x.id === device) || s?.devices[0],
    local = d?.id === "local",
    track = d?.queue[d.index],
    playing = ["播放中", "已拉流", "等待拉流"].includes(d?.status);
  useEffect(() => {
    const el = audio.current;
    if (!el) return;
    if (!local || !d.path) {
      el.pause();
      el.removeAttribute("src");
      block(false);
      return;
    }
    if (el.getAttribute("src") !== d.path) el.src = d.path;
    if (d.status === "已暂停") el.pause();
    else if (playing && el.paused && !el.ended)
      el.play()
        .then(() => block(false))
        .catch(() => block(true));
  }, [local, d?.path, d?.status]);
  useEffect(() => {
    if (audio.current && local) audio.current.volume = d.volume / 100;
  }, [local, d?.volume]);
  if (!s) return <main>{toast || "正在连接…"}</main>;
  const form = (fn) => (e) => {
    e.preventDefault();
    fn(Object.fromEntries(new FormData(e.target)), e.target);
  };
  function play() {
    if (blocked) {
      audio.current
        .play()
        .then(() => block(false))
        .catch(() => notify("浏览器无法播放该格式"));
      return;
    }
    if (playing) run("pause");
    else if (track) run("play");
    else
      run("start", {
        track: {
          Title: "音箱测试音",
          ID: "@test",
          Platform: "local",
          Duration: 2,
          Artist: "小爱播放",
        },
      });
  }
  return (
    <>
      <audio
        ref={audio}
        onEnded={(e) => run("ended", { value: e.target.getAttribute("src") })}
      />
      <header>
        <Brand />
        <nav>
          {menu.map(([title, Icon], i) => (
            <button
              key={i}
              className={tab === i ? "on" : ""}
              onClick={() => go(i)}
            >
              <Icon />
              {title}
            </button>
          ))}
        </nav>
        <button title="退出登录" onClick={logout}>
          <LogOut />
        </button>
      </header>
      <main className="layout">
        <aside className="deck">
          <label className="device">
            <Headphones />
            <select
              aria-label="播放设备"
              value={d.id}
              onChange={(e) => choose(e.target.value)}
            >
              {s.devices.map((x) => (
                <option key={x.id} value={x.id}>
                  {x.name}
                </option>
              ))}
            </select>
          </label>
          <Album playing={playing} />
          <div className="meta">
            <small>{blocked ? "点击播放键开始试听" : d.status}</small>
            <h2>{track?.Title || "准备就绪"}</h2>
            <span>
              {track?.Artist || (local ? "点击播放键试听测试音" : d.model)}
            </span>
          </div>
          <div className="transport">
            <button title="上一首" onClick={() => run("prev")}>
              <SkipBack />
            </button>
            <button
              className="play"
              title={playing && !blocked ? "暂停" : "播放"}
              onClick={play}
            >
              {playing && !blocked ? <Pause /> : <Play />}
            </button>
            <button title="下一首" onClick={() => run("next")}>
              <SkipForward />
            </button>
          </div>
          <div className="sound">
            <Volume2 />
            <input
              key={d.id + d.volume}
              aria-label="音量"
              type="range"
              min="0"
              max="100"
              defaultValue={d.volume}
              onPointerUp={(e) => run("volume", { value: e.target.value })}
              onKeyUp={(e) => run("volume", { value: e.target.value })}
            />
            <button title="停止" onClick={() => run("stop")}>
              <Square />
            </button>
          </div>
        </aside>
        <section className="content">
          <h1>
            {
              [
                "搜索音乐",
                "播放队列",
                "家庭音箱",
                "授权音源",
                "流转记录",
                "播放设置",
              ][tab]
            }
          </h1>
          {tab === 0 && (
            <>
              <form
                className="bar"
                onSubmit={form(({ query }) => search(query))}
              >
                <Search />
                <input
                  name="query"
                  aria-label="搜索"
                  placeholder="输入歌名或歌手"
                  type="search"
                />
                <button disabled={pending}>
                  {pending ? "搜索中" : "搜索"}
                </button>
              </form>
              {!s.sources.some((x) => x.Enabled) && (
                <button className="notice" onClick={() => go(3)}>
                  在线播放需配置授权音源 <Plus />
                </button>
              )}
            </>
          )}
          {tab <= 1 && (
            <>
              <div className="line">
                <h3>
                  {tab === 0 ? "可选曲目" : "当前设备"} ·{" "}
                  {tab === 0 ? results.length : d.queue.length}
                </h3>
                {tab === 1 && (
                  <button onClick={() => run("clear")}>清空队列</button>
                )}
              </div>
              {(tab === 0 ? results : d.queue).map((t, i) => (
                <div className="row" key={i}>
                  <span className="tile">
                    {tab === 1 && i === d.index ? <AudioLines /> : <Music2 />}
                  </span>
                  <div className="grow">
                    <b>{t.Title}</b>
                    <small>
                      {[names[t.Platform], t.Artist, t.Album]
                        .filter(Boolean)
                        .join(" · ")}
                    </small>
                  </div>
                  {tab === 0 && (
                    <button
                      title="加入队列"
                      onClick={() => run("add", { track: t }, "已加入队列")}
                    >
                      <Plus />
                    </button>
                  )}
                  <button
                    title="播放这首"
                    onClick={() =>
                      tab === 0
                        ? run("start", { track: t })
                        : run("select", { value: String(i) })
                    }
                  >
                    <Play />
                  </button>
                </div>
              ))}
              {(tab ? d.queue : results).length === 0 && (
                <p>
                  {tab
                    ? "队列为空，可从点歌页添加歌曲。"
                    : pending
                      ? "正在搜索各平台…"
                      : "暂无结果，请更换关键词或检查网络。"}
                </p>
              )}
            </>
          )}
          {tab === 2 && (
            <>
              <div className="line">
                <span>{s.login || "未连接小米账号"}</span>
                <button className="primary" onClick={() => run("qr")}>
                  <QrCode />
                  扫码登录
                </button>
              </div>
              {s.qr && (
                <img className="qr" src={s.qr} alt="小米账号登录二维码" />
              )}
              {s.connected && (
                <div className="line">
                  <button onClick={() => run("refresh")}>刷新设备</button>
                  <button
                    onClick={() =>
                      confirm("确认移除本机的小米授权？") && run("disconnect")
                    }
                  >
                    断开账号
                  </button>
                </div>
              )}
              {s.devices.map((x) => (
                <div key={x.id}>
                  <div className="row">
                    <Speaker />
                    <div className="grow">
                      <b>{x.name}</b>
                      <small>
                        {x.model} · {x.status} {x.warning}
                      </small>
                    </div>
                    <select
                      aria-label={x.name + "模式"}
                      value={x.mode}
                      onChange={(e) =>
                        run("mode", { device: x.id, value: e.target.value })
                      }
                    >
                      <option value="off">未启用</option>
                      <option value="observe">观察</option>
                      <option value="take">接管</option>
                    </select>
                  </div>
                  {x.model === "OH2" && (
                    <small>
                      OH2 兼容模式 · FLAC 支持未验证，自动使用 MP3，最高 320
                      kbps。
                    </small>
                  )}
                  {x.id !== "local" && x.mode === "take" && (
                    <button
                      className="notice"
                      onClick={() => {
                        if (
                          confirm(
                            "将打断当前播放，向「" +
                              x.name +
                              "」下发 2 秒测试音。是否继续？",
                          )
                        ) {
                          choose(x.id);
                          run(
                            "probe",
                            { device: x.id },
                            "已提交音箱测试，请查看记录并确认出声",
                          );
                        }
                      }}
                    >
                      <Speaker />
                      向此音箱发送测试音
                    </button>
                  )}
                </div>
              ))}
              <p>
                观察模式仅记录意图。启用接管前，请在设置中填写 NAS
                局域网地址。使用播放器顶部的设备菜单切换输出。
              </p>
              <h3>模拟口令 · {d.name}</h3>
              <form
                className="bar"
                onSubmit={form(({ query }) =>
                  run("voice", { query }, "已提交，请查看记录"),
                )}
              >
                <Mic />
                <input required name="query" defaultValue="我想听音箱测试音" />
                <button>提交</button>
              </form>
            </>
          )}
          {tab === 3 && (
            <>
              <p>仅导入有权使用的来源。上传脚本或填写公开 HTTPS 服务地址。</p>
              <form
                className="stack"
                onSubmit={form(async ({ name, type, file, value }, el) => {
                  if (importing) return;
                  if (!file?.size && !value)
                    return notify("请选择脚本文件或填写地址");
                  if (file?.size > 2097152) return notify("文件上限 2 MB");
                  setImporting(true);
                  try {
                    if (
                      await run(
                        "source",
                        {
                          name,
                          value: file.size ? await file.text() : value,
                          enabled: type === "script",
                        },
                        "已添加来源",
                      )
                    )
                      el.reset();
                  } finally {
                    setImporting(false);
                  }
                })}
              >
                <input required name="name" placeholder="音源名称" />
                <select name="type" aria-label="来源类型">
                  <option value="script">LX 脚本文件或链接</option>
                  <option value="http">HTTP 解析服务</option>
                </select>
                <input type="file" name="file" accept=".js" />
                <input
                  name="value"
                  placeholder="或输入 HTTPS 地址"
                  type="url"
                />
                <button className="primary" disabled={importing}>
                  <Plus />
                  {importing ? "正在初始化…" : "添加音源"}
                </button>
              </form>
              {s.sources.map((x) => (
                <div className="row" key={x.ID}>
                  <Radio />
                  <div className="grow">
                    <b>{x.Name}</b>
                    <small>
                      {x.Kind} · 解析 {x.OK} · 已发首包 {x.Pulled} · 失败{" "}
                      {x.Bad}
                    </small>
                  </div>
                  <button
                    onClick={() =>
                      run("toggle", { id: x.ID, enabled: !x.Enabled })
                    }
                  >
                    {x.Enabled ? "停用" : "启用"}
                  </button>
                  <button
                    title="删除"
                    onClick={() =>
                      confirm("删除这个来源？") && run("delete", { id: x.ID })
                    }
                  >
                    <Trash2 />
                  </button>
                </div>
              ))}
            </>
          )}
          {tab === 4 && (
            <>
              {!s.logs.length && (
                <p>还没有记录。播放测试音或在音箱页提交模拟口令。</p>
              )}
              {s.logs.map((x, i) => (
                <div key={i} className="row">
                  <div className="grow">
                    <b>
                      {x.query} · {x.detail}
                    </b>
                    <small>
                      {x.device} · {new Date(x.time).toLocaleString()}
                    </small>
                  </div>
                  <small>{x.ms} ms</small>
                </div>
              ))}
            </>
          )}
          {tab === 5 && (
            <form
              className="stack"
              onSubmit={form(({ value, wide, quality }) =>
                run("settings", { value, enabled: !!wide, quality }, "已保存"),
              )}
            >
              <label>
                音箱取流地址
                <input
                  name="value"
                  defaultValue={s.base}
                  placeholder="http://192.168.1.100:18765"
                />
              </label>
              <label>
                首选音质
                <select name="quality" defaultValue={s.quality}>
                  <option value="128k">128 kbps</option>
                  <option value="320k">320 kbps</option>
                  <option value="flac">FLAC · 需设备支持</option>
                </select>
              </label>
              <label>
                <input type="checkbox" name="wide" defaultChecked={s.wide} />{" "}
                允许「播放…」口令
              </label>
              <p>
                说「我想听歌」或「随便放一首」可随机点歌。指定歌曲找不到时，会先尝试同名歌曲或同歌手作品，再随机播放。宽松模式可能误识别其他请求。
              </p>
              <button className="primary">
                <CircleCheck />
                保存设置
              </button>
            </form>
          )}
        </section>
      </main>
      {toast && (
        <div className="toast" role="status">
          {toast}
        </div>
      )}
    </>
  );
}
createRoot(document.getElementById("root")).render(<App />);
