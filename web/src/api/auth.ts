import { request } from './request';

export interface AuthSession {
  authenticated: boolean;
  username: string;
  role: string;
  expiresAt?: string;
  defaultDeviceId?: string;
}

export function getSession(): Promise<AuthSession> {
  return request<AuthSession>('auth/me');
}

export function login(username: string, password: string): Promise<AuthSession> {
  return request<AuthSession>('auth/login', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ account: username, password }),
  });
}

export function logout(): Promise<{ success: boolean }> {
  return request<{ success: boolean }>('auth/logout', { method: 'POST' });
}




export interface AuthOptions { registrationEnabled: boolean; emailVerificationRequired: boolean; }
export function getAuthOptions(): Promise<AuthOptions> { return request<AuthOptions>('auth/options'); }
export function register(email: string, username: string, password: string): Promise<{ verificationRequired: boolean; email?: string; created?: boolean }> {
  return request<{ verificationRequired: boolean; email?: string; created?: boolean }>('auth/register', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({email,username,password}) });
}
export function verifyRegistrationEmail(email: string, code: string): Promise<{verified:boolean}> {
  return request<{verified:boolean}>('auth/verify-email', {method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({email,code})});
}

export function sendPasswordCode(): Promise<{sent:boolean}> {
  return request<{sent:boolean}>('auth/password/send-code',{method:'POST'});
}
export function changePassword(currentPassword:string,newPassword:string,code:string): Promise<{success:boolean}> {
  return request<{success:boolean}>('auth/password/change',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({currentPassword,newPassword,code})});
}
