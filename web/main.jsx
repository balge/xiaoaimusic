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
const timeLabel = (seconds) =>
  Math.floor(seconds / 60) +
  ":" +
  String(Math.floor(seconds % 60)).padStart(2, "0");
function OutputSettings({ speaker, run, notify }) {
  const [kind, setKind] = useState(speaker.output);
  const [sinks, setSinks] = useState([]);
  const [sink, setSink] = useState(speaker.sink);
  const [busy, setBusy] = useState(false);
  async function refresh() {
    setBusy(true);
    try {
      const result = await api("sinks");
      setSinks(result);
      if (!result.includes(sink)) setSink("");
      if (!result.length) notify("没有发现宿主机音频端点");
    } catch (err) {
      notify(err.message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <details className="route">
      <summary>
        播放输出 ·{" "}
        {
          { pulse: "容器主动推送", radio: "容器连续流", legacy: "逐曲兼容" }[
            speaker.output
          ]
        }
      </summary>
      <div className="stack">
        <select
          aria-label={speaker.name + "播放输出"}
          value={kind}
          onChange={(e) => setKind(e.target.value)}
        >
          <option value="pulse">容器主动推送 · 宿主机音频端点</option>
          <option value="radio">容器连续流 · HTTP 降级</option>
          <option value="legacy">逐曲兼容 · 音箱拉流</option>
        </select>
        {kind === "pulse" ? (
          <>
            <p>
              先在宿主机连接目标音箱并挂载 PulseAudio
              套接字。只选择已确认对应此音箱的蓝牙或 AirPlay 输出。
            </p>
            <button onClick={refresh} disabled={busy}>
              {busy ? "检测中…" : "检测音频端点"}
            </button>
            <select
              aria-label="音频端点"
              value={sink}
              onChange={(e) => setSink(e.target.value)}
            >
              <option value="">选择已连接的端点</option>
              {sink && !sinks.includes(sink) && (
                <option value={sink}>{sink}</option>
              )}
              {sinks.map((v) => (
                <option key={v} value={v}>
                  {v}
                </option>
              ))}
            </select>
          </>
        ) : (
          <p>
            {kind === "radio"
              ? "音箱首次连接 HTTP 长流，容器负责解码、暂停和连续切歌。需要设置音箱取流地址。"
              : "每首歌单独下发地址，由音箱请求播放和报告进度。"}
          </p>
        )}
        <button
          className="primary"
          disabled={busy || (kind === "pulse" && !sink)}
          onClick={() =>
            run(
              "output",
              { device: speaker.id, value: kind, name: sink },
              "已保存播放输出",
            )
          }
        >
          保存播放输出
        </button>
      </div>
    </details>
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
    playing = ["播放中", "已拉流", "等待拉流", "缓冲中"].includes(d?.status);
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
            <small>
              {blocked
                ? "点击播放键开始试听"
                : d.status === "正在查找"
                  ? "正在查找 · 等待平台响应"
                  : d.status}
            </small>
            <h2>{track?.Title || "准备就绪"}</h2>
            {!local && d.output !== "legacy" && d.path && (
              <div className="elapsed">
                {d.output === "pulse" ? "主动推送" : "连续流"} ·{" "}
                {timeLabel(d.elapsedMs / 1000)}
                {track?.Duration > 0 && " / " + timeLabel(track.Duration)}
              </div>
            )}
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
                  {x.id !== "local" && (
                    <OutputSettings
                      key={x.id + x.output + x.sink}
                      speaker={x}
                      run={run}
                      notify={notify}
                    />
                  )}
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
                观察模式只记录意图。HTTP
                输出需要设置取流地址。切换输出前请停止播放，在播放器顶部选择目标设备。
              </p>
              <h3>模拟口令 · {d.name}</h3>
              <p>
                试试「我要听歌」「放一首好听的歌」或「放一首周杰伦的歌」。接管后可在队列中查看后续曲目。
              </p>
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
              <form
                className="stack"
                onSubmit={form(({ rotateOn, rotateCount, rotateHours, rotateHealth }) =>
                  run(
                    "rotation",
                    {
                      enabled: !!rotateOn,
                      count: Number(rotateCount),
                      hours: Number(rotateHours),
                      health: Number(rotateHealth),
                    },
                    "已保存轮换设置",
                  ),
                )}
              >
                <label>
                  <input
                    type="checkbox"
                    name="rotateOn"
                    defaultChecked={s.rotation?.Enabled}
                  />{" "}
                  自动轮换音源（安禾音源监测站）
                </label>
                <p>
                  按监测站最新检测结果排名（QQ/网易云优先、延迟与近期稳定性计入），自动选取最好的音源导入并替换上一批自动音源，手动添加的不受影响。
                  {s.rotation?.Last
                    ? ` 上次轮换 ${new Date(s.rotation.Last * 1000).toLocaleString()}。`
                    : ""}
                  {s.rotation?.Status ? ` ${s.rotation.Status}` : ""}
                </p>
                <label>
                  每次选取源数量（1–5）
                  <input
                    required
                    type="number"
                    min="1"
                    max="5"
                    step="1"
                    name="rotateCount"
                    defaultValue={s.rotation?.Count ?? 2}
                  />
                </label>
                <label>
                  拉取间隔（小时，1–168）
                  <input
                    required
                    type="number"
                    min="1"
                    max="168"
                    step="1"
                    name="rotateHours"
                    defaultValue={s.rotation?.Hours ?? 4}
                  />
                </label>
                <label>
                  健康检测间隔（分钟，5–1440，坏了立即轮换）
                  <input
                    required
                    type="number"
                    min="5"
                    max="1440"
                    step="1"
                    name="rotateHealth"
                    defaultValue={s.rotation?.Health ?? 30}
                  />
                </label>
                <button className="primary">
                  <CircleCheck />
                  保存轮换设置
                </button>
                <button
                  type="button"
                  onClick={() =>
                    run("rotate", {}, "已开始拉取，稍后刷新查看")
                  }
                >
                  立即拉取一次
                </button>
              </form>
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
                      {x.Kind}
                      {x.Auto ? " · 自动轮换" : ""} · 解析 {x.OK} · 已发首包{" "}
                      {x.Pulled} · 失败{" "}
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
              onSubmit={form(({ value, wide, quality, timeout, failAction }) =>
                run(
                  "settings",
                  {
                    value,
                    enabled: !!wide,
                    quality,
                    timeout: Number(timeout),
                    failAction,
                  },
                  "已保存",
                ),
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
                起播超时（秒）
                <input
                  required
                  type="number"
                  min="1"
                  max="120"
                  step="1"
                  name="timeout"
                  defaultValue={s.timeout ?? 10}
                />
              </label>
              <p>
                默认 10 秒，可设 1–120
                秒。音箱语音点歌从收到口令到起播共用这段时间。超时后尝试恢复音箱原生播放。等待时可停止或重新点歌。
              </p>
              <label>
                首选音质
                <select name="quality" defaultValue={s.quality}>
                  <option value="128k">128 kbps</option>
                  <option value="320k">320 kbps</option>
                  <option value="flac">FLAC · 需设备支持</option>
                </select>
              </label>
              <label>
                起播失败时
                <select name="failAction" defaultValue={s.failAction ?? "prompt"}>
                  <option value="prompt">提示换一首歌（不回退原生）</option>
                  <option value="native">回退小爱原生播放</option>
                </select>
              </label>
              <label>
                <input type="checkbox" name="wide" defaultChecked={s.wide} />{" "}
                允许「播放…」口令
              </label>
              <p>
                说「我要听歌」或「放一首好听的歌」生成随机歌单，说「放一首某某的歌」生成歌手歌单。每次最多五首。指定歌手后不会换人。宽松模式可能误识别其他请求。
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
