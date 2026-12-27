<script setup lang="ts">
import { onMounted, ref } from 'vue';
import { getAuthOptions, login, register, verifyRegistrationEmail } from '../api/auth';
import type { AuthSession } from '../api/auth';

const emit = defineEmits<{ authenticated: [session: AuthSession] }>();
const mode = ref<'login'|'register'|'verify'>('login');
const account = ref('');
const email = ref('');
const username = ref('');
const password = ref('');
const confirmPassword = ref('');
const code = ref('');
const registrationEnabled = ref(false);
const verificationRequired = ref(true);
const loading = ref(false);
const error = ref('');
const message = ref('');

async function loadOptions() {
  try {
    const options = await getAuthOptions();
    registrationEnabled.value = options.registrationEnabled;
    verificationRequired.value = options.emailVerificationRequired;
  } catch { registrationEnabled.value = false; }
}
async function submitLogin(): Promise<void> {
  if (loading.value) return;
  // Dismiss the login keyboard before the request can transition the page.
  // Waiting until device selection is too late: the input may be unmounted.
  if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  loading.value = true; error.value = ''; message.value = '';
  try {
    const session = await login(account.value.trim(), password.value);
    password.value = ''; emit('authenticated', session);
  } catch (cause) { error.value = cause instanceof Error ? cause.message : '登录失败，请重试'; }
  finally { loading.value = false; }
}
async function submitRegister(): Promise<void> {
  if (loading.value) return;
  error.value=''; message.value='';
  if (password.value.length < 8) { error.value='密码至少需要 8 个字符'; return; }
  if (password.value !== confirmPassword.value) { error.value='两次输入的密码不一致'; return; }
  loading.value=true;
  try {
    const result=await register(email.value.trim(),username.value.trim(),password.value);
    if (result.verificationRequired) {
      mode.value='verify';
      message.value=`验证码已发送至 ${email.value.trim()}`;
    } else {
      mode.value='login'; account.value=email.value.trim(); password.value=''; confirmPassword.value='';
      message.value='注册成功，请登录。';
    }
  } catch(cause) { error.value=cause instanceof Error?cause.message:'注册失败，请重试'; }
  finally { loading.value=false; }
}
async function submitVerify(): Promise<void> {
  if (loading.value) return;
  loading.value=true;error.value='';message.value='';
  try {
    await verifyRegistrationEmail(email.value.trim(),code.value.trim());
    mode.value='login';account.value=email.value.trim();password.value='';code.value='';
    message.value='邮箱验证成功，账号已激活，请登录。';
  } catch(cause) { error.value=cause instanceof Error?cause.message:'验证失败'; }
  finally { loading.value=false; }
}
onMounted(()=>void loadOptions());
</script>

<template>
  <main class="login-page">
    <form v-if="mode==='login'" class="login-card" @submit.prevent="submitLogin">
      <div class="login-brand">DroidCast</div><h1>登录</h1><p class="login-description">使用管理员账号、邮箱或用户名登录。</p>
      <label>邮箱 / 用户名<input v-model="account" autocomplete="username" placeholder="请输入邮箱或用户名" required /></label>
      <label>密码<input v-model="password" type="password" autocomplete="current-password" placeholder="请输入密码" required /></label>
      <p v-if="error" class="login-error" role="alert">{{ error }}</p><p v-if="message" class="login-message">{{ message }}</p>
      <button type="submit" :disabled="loading || !account || !password">{{ loading ? '正在登录…' : '登录' }}</button>
      <button v-if="registrationEnabled" type="button" class="link-button" @click="mode='register';error='';message=''">创建普通用户账号</button>
    </form>

    <form v-else-if="mode==='register'" class="login-card" @submit.prevent="submitRegister">
      <div class="login-brand">DroidCast</div><h1>注册账号</h1><p class="login-description">邮箱为必填项，用户名为可选项。</p>
      <label>邮箱<input v-model="email" type="email" autocomplete="email" placeholder="name@example.com" required /></label>
      <label>用户名（可选）<input v-model="username" autocomplete="username" placeholder="不填写则使用邮箱登录" /></label>
      <label>密码<input v-model="password" type="password" autocomplete="new-password" minlength="8" required /></label>
      <label>确认密码<input v-model="confirmPassword" type="password" autocomplete="new-password" minlength="8" required /></label>
      <p v-if="verificationRequired" class="login-description">注册后需要通过邮箱验证码激活账号。</p>
      <p v-if="error" class="login-error" role="alert">{{ error }}</p>
      <button type="submit" :disabled="loading">{{ loading?'提交中…':'注册' }}</button>
      <button type="button" class="link-button" @click="mode='login';error=''">返回登录</button>
    </form>

    <form v-else class="login-card" @submit.prevent="submitVerify">
      <div class="login-brand">DroidCast</div><h1>验证邮箱</h1>
      <p class="login-description">请输入发送到 {{ email }} 的 6 位验证码。</p>
      <label>邮箱验证码<input v-model="code" inputmode="numeric" autocomplete="one-time-code" maxlength="6" required /></label>
      <p v-if="error" class="login-error" role="alert">{{ error }}</p><p v-if="message" class="login-message">{{ message }}</p>
      <button type="submit" :disabled="loading || code.length!==6">{{ loading?'验证中…':'验证并激活账号' }}</button>
      <button type="button" class="link-button" @click="mode='register';code='';error=''">返回注册</button>
    </form>
  </main>
</template>
<style scoped>
.login-page{min-height:100dvh;display:grid;place-items:center;padding:24px;background:#090909;color:#f5f5f5;font-family:system-ui,sans-serif}.login-card{width:min(100%,380px);display:grid;gap:16px;padding:30px;border:1px solid #303030;border-radius:18px;background:#171717;box-shadow:0 20px 70px #0008}.login-brand{font-size:13px;letter-spacing:.08em;color:#9ca3af}h1{margin:0;font-size:24px}.login-description{margin:-8px 0 2px;color:#9ca3af;font-size:13px}label{display:grid;gap:8px;font-size:13px;color:#d1d5db}input{width:100%;box-sizing:border-box;padding:12px;border:1px solid #454545;border-radius:9px;background:#101010;color:#fff;font:inherit;font-size:16px}button{padding:12px;border:0;border-radius:9px;background:#2563eb;color:#fff;font:inherit;font-weight:600;cursor:pointer}button:disabled{opacity:.5;cursor:not-allowed}.login-error{margin:0;color:#f87171;font-size:13px}.login-message{margin:0;color:#4ade80;font-size:13px}.link-button{background:transparent;color:#93c5fd;padding:4px}
</style>
