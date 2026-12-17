const QUEUE_KEY = 'verblore_mobile_queue_v1';
const TOKEN_KEY = 'verblore_mobile_write_token';

const $ = (s) => document.querySelector(s);
let space = 'personal';
let mediaRecorder = null;
let recordedChunks = [];
let recordedBlob = null;

const tokenInput = $('#m-token');
const statusEl = $('#m-status');
const recBtn = $('#m-rec-btn');
const audioPreview = $('#m-audio-preview');

if (tokenInput) {
  tokenInput.value = localStorage.getItem(TOKEN_KEY) || '';
  tokenInput.addEventListener('change', () => {
    const v = tokenInput.value.trim();
    if (v) localStorage.setItem(TOKEN_KEY, v);
    else localStorage.removeItem(TOKEN_KEY);
  });
}

document.querySelectorAll('[data-space]').forEach((btn) => {
  btn.onclick = () => {
    space = btn.dataset.space;
    document.querySelectorAll('[data-space]').forEach((b) => b.classList.toggle('active', b === btn));
  };
});

function setStatus(msg) {
  if (statusEl) statusEl.textContent = msg;
}

function readQueue() {
  try {
    return JSON.parse(localStorage.getItem(QUEUE_KEY) || '[]');
  } catch {
    return [];
  }
}

function writeQueue(list) {
  localStorage.setItem(QUEUE_KEY, JSON.stringify(list));
  const wrap = $('#m-pending');
  const cnt = $('#m-pending-count');
  if (cnt) cnt.textContent = String(list.length);
  if (wrap) wrap.hidden = list.length === 0;
}

writeQueue(readQueue());

async function sendQuick(payload, file) {
  const token = (tokenInput?.value || '').trim();
  const headers = {};
  if (token) headers.Authorization = 'Bearer ' + token;
  let body;
  if (file) {
    body = new FormData();
    Object.entries(payload).forEach(([k, v]) => {
      if (v) body.append(k, v);
    });
    body.append('file', file, file.name || 'voice.webm');
  } else {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(payload);
  }
  const resp = await fetch('/api/capture/quick', { method: 'POST', headers, body });
  const data = await resp.json().catch(() => ({}));
  if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
  return data;
}

if (recBtn) {
  recBtn.onclick = async () => {
    if (mediaRecorder && mediaRecorder.state === 'recording') {
      mediaRecorder.stop();
      recBtn.textContent = '开始语音速记';
      recBtn.classList.remove('recording');
      return;
    }
    if (!navigator.mediaDevices?.getUserMedia || typeof MediaRecorder === 'undefined') {
      setStatus('当前浏览器不支持直接录音，可用右侧文件选择器上传语音备忘录。');
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      recordedChunks = [];
      recordedBlob = null;
      const mime = MediaRecorder.isTypeSupported('audio/mp4') ? 'audio/mp4' : 'audio/webm';
      mediaRecorder = new MediaRecorder(stream, { mimeType: mime });
      mediaRecorder.ondataavailable = (ev) => {
        if (ev.data && ev.data.size > 0) recordedChunks.push(ev.data);
      };
      mediaRecorder.onstop = () => {
        stream.getTracks().forEach((t) => t.stop());
        recordedBlob = new Blob(recordedChunks, { type: mime });
        const ext = mime.includes('mp4') ? 'm4a' : 'webm';
        recordedBlob.name = `voice-${Date.now()}.${ext}`;
        audioPreview.src = URL.createObjectURL(recordedBlob);
        audioPreview.hidden = false;
        setStatus('录音已就绪，点击「保存到记忆库」后将自动排队转写。');
      };
      mediaRecorder.start();
      recBtn.textContent = '停止录音';
      recBtn.classList.add('recording');
      setStatus('正在录音…');
    } catch (e) {
      setStatus('无法开启麦克风：' + e.message);
    }
  };
}

$('#m-form')?.addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const submitBtn = $('#m-submit');
  const payload = {
    space,
    type: $('#m-type').value,
    project: $('#m-project').value.trim(),
    title: $('#m-title').value.trim(),
    text: $('#m-text').value.trim(),
  };
  const pickedFile = $('#m-file').files?.[0] || recordedBlob || null;
  if (!payload.text && !pickedFile) {
    setStatus('请输入内容或录制/选择一段语音。');
    return;
  }
  submitBtn.disabled = true;
  setStatus('正在保存…');
  try {
    await sendQuick(payload, pickedFile);
    $('#m-title').value = '';
    $('#m-text').value = '';
    $('#m-file').value = '';
    recordedBlob = null;
    audioPreview.hidden = true;
    setStatus(pickedFile?.type?.startsWith('audio/') ? '已保存语音，后台将自动转写并整理。' : '已保存到记忆库。');
  } catch (e) {
    if (!pickedFile && !navigator.onLine) {
      const q = readQueue();
      q.push(payload);
      writeQueue(q);
      $('#m-text').value = '';
      setStatus('当前离线，已暂存到本地，联网后点下方补发。');
    } else {
      setStatus('保存失败：' + e.message);
    }
  } finally {
    submitBtn.disabled = false;
  }
});

$('#m-flush')?.addEventListener('click', async () => {
  const q = readQueue();
  const remain = [];
  for (const item of q) {
    try {
      await sendQuick(item, null);
    } catch {
      remain.push(item);
    }
  }
  writeQueue(remain);
  setStatus(remain.length ? `仍有 ${remain.length} 条未发送成功。` : '离线暂存已全部同步。');
});
