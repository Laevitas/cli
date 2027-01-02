import { test, expect } from '@playwright/test';
import { createHash } from 'node:crypto';

const origin='https://apiv2.devitas.ch';
const address='0x1111111111111111111111111111111111111111';
const token='lva_session_'+'a'.repeat(43), credit='test-credit-token';
async function setup(page,{badChallenge=false,walletKind='base',sessionLifetime=900000}={}) {
  const calls=[];
  const walletAddress=walletKind==='solana'?'11111111111111111111111111111111':address;
  const network=walletKind==='solana'?'solana:devnet':'eip155:84532';
  await page.addInitScript(kind => {
    const events=new Map();window.walletCalls=[];
    if(kind==='solana') {
      const account={address:'11111111111111111111111111111111',publicKey:new Uint8Array(32),chains:['solana:devnet'],features:['solana:signMessage']};
      const wallet={version:'1.0.0',name:'Test Solana wallet',chains:['solana:devnet'],accounts:[account],features:{
        'standard:connect':{version:'1.0.0',connect:async()=>{window.walletCalls.push({method:'connect'});return {accounts:[account]};}},
        'solana:signMessage':{version:'1.0.0',signMessage:async({message})=>{window.walletCalls.push({method:'signMessage'});return [{signedMessage:message,signature:new Uint8Array(64)}];}},
        'standard:events':{version:'1.0.0',on:()=>()=>{}},
      }};
      window.addEventListener('wallet-standard:app-ready',event=>event.detail.register(wallet));
      return;
    }
    const provider={
      request:async({method,params})=>{window.walletCalls.push({method,params});if(['eth_requestAccounts','eth_accounts'].includes(method))return ['0x1111111111111111111111111111111111111111'];if(method==='eth_chainId')return '0x14a34';if(method==='personal_sign')return '0x'+'11'.repeat(65);throw new Error('Unexpected wallet method');},
      on:(event,fn)=>{events.set(event,[...(events.get(event)||[]),fn]);},
      removeListener:(event,fn)=>events.set(event,(events.get(event)||[]).filter(x=>x!==fn)),
    };
    window.emitWallet=(event)=>{for(const f of events.get(event)||[])f([]);};
    window.addEventListener('eip6963:requestProvider',()=>window.dispatchEvent(new CustomEvent('eip6963:announceProvider',{detail:{info:{uuid:'11111111-1111-4111-8111-111111111111',name:'Test wallet'},provider}})));
  },walletKind);
  await page.route(origin+'/**',async route=>{
    const req=route.request(), pathname=new URL(req.url()).pathname;
    calls.push({path:pathname,method:req.method(),headers:req.headers()});
    let body={}, status=200;
    if(pathname.endsWith('/auth/challenge')) {
      const now=Date.now();
      body={id:'11111111-1111-4111-8111-111111111111',audience:new URL(page.url()).origin,apiOrigin:origin,address:walletAddress,kind:walletKind,network,nonce:'a'.repeat(32),token:'b'.repeat(64),issuedAt:new Date(now).toISOString(),expiresAt:new Date(now+300000).toISOString()};
      body.message=`${new URL(page.url()).host} wants you to sign in with your ${walletKind==='base'?'Ethereum':'Solana'} account:\n${walletAddress}\n\nSign in to Laevitas Agents. This does not authorize a payment or access to a dashboard account.\n\nURI: ${origin}/api/v1/agents\nVersion: 1\nChain ID: ${walletKind==='base'?'84532':network}\nNonce: ${body.nonce}\nIssued At: ${body.issuedAt}\nExpiration Time: ${body.expiresAt}`;
      if(badChallenge)body.message+='\nSign a payment instead';
    } else if(pathname.endsWith('/auth/verify')) {
      body={sessionToken:token,creditToken:credit,expiresAt:new Date(Date.now()+sessionLifetime).toISOString(),account:{id:'fixture',wallet:{kind:walletKind,address:walletAddress,network}}};
    } else if(pathname.endsWith('/sandbox/market-snapshot')) body={synthetic:true,price:100};
    else if(pathname.endsWith('/credits/claim')) {status=403;body={code:'starter_ineligible',message:'Starter credits require an established wallet or a qualifying purchase.'};}
    else if(pathname.endsWith('/credits'))body={creditsRemaining:1000};
    else if(pathname.endsWith('/agents/catalog'))body={stage:'live',plans:[]};
    else if(pathname.endsWith('/perpetuals/carry'))body={data:[{instrument_name:'BTC-PERPETUAL',funding_rate_close:0.0001}]};
    else if(pathname.endsWith('/options/catalog')){status=402;body={error:'payment_required',x402Version:2};}
    else if(pathname.endsWith('/me'))body={wallet:{kind:'base',address,network:'eip155:84532'}};
    await route.fulfill({status,contentType:'application/json',headers:{'access-control-allow-origin':'*','x-credits-remaining':'999'},body:JSON.stringify(body)});
  });
  await page.goto('/?command=agent%20claim');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  return calls;
}

async function login(page,walletName='Test wallet Base / EVM') {
  await page.evaluate(()=>{window.loginResult=window.laevitasTerminal.run({args:['agent','login']});});
  await expect(page.getByRole('dialog')).toBeVisible();
  await page.getByRole('button',{name:walletName}).click();
  const result=await page.evaluate(()=>window.loginResult);
  expect(result.exitCode).toBe(0);expect(result.json.data.authenticated).toBe(true);
  expect(result.stdout).not.toContain(token);expect(result.stdout).not.toContain(credit);
}

test('real WASM CLI runs without a wallet; query strings never execute commands',async({page})=>{
  const calls=await setup(page);
  expect(calls.some(x=>x.path.endsWith('/credits/claim'))).toBe(false);
  const result=await page.evaluate(()=>window.laevitasTerminal.run({args:['agent','sample']}));
  expect(result.exitCode).toBe(0);expect(result.json.data.synthetic).toBe(true);
  const version=await page.evaluate(()=>window.laevitasTerminal.run({args:['version']}));
  expect(version.stdout).toContain(await page.locator('#version').textContent());
  expect(await page.evaluate(()=>window.walletCalls)).toEqual([]);
  await page.getByRole('button',{name:'Try free sample',exact:true}).click();
  await expect(page.locator('#output')).toContainText('synthetic');
  expect(await page.locator('.brand img').evaluate(img=>img.naturalWidth)).toBeGreaterThan(0);
  await page.screenshot({path:'artifacts/desktop.png',fullPage:true});
});

test('wallet sign-in uses the existing session and credits without payment signing or durable storage',async({page,context})=>{
  await context.addCookies([{name:'unrelated-dashboard-cookie',value:'private-fixture',domain:'apiv2.devitas.ch',path:'/'}]);
  const calls=await setup(page);await login(page);
  const data=await page.evaluate(()=>window.laevitasTerminal.run({args:['perps','carry','BTC-PERPETUAL','-p','1h','-n','1','-o','json']}));
  expect(data.exitCode).toBe(0);expect(data.json.success).toBe(true);expect(data.json.data).toHaveLength(1);
  const request=calls.find(x=>x.path.endsWith('/perpetuals/carry'));
  expect(request.headers['x-credit-token']).toBe(credit);expect(request.headers.cookie).toBeUndefined();expect(request.headers.authorization).toBeUndefined();
  const rejected=await page.evaluate(()=>window.laevitasTerminal.run({args:['agent','claim']}));
  expect(rejected.exitCode).toBe(1);expect(rejected.stdout).toContain('established wallet');
  const unpaid=await page.evaluate(()=>window.laevitasTerminal.run({args:['options','catalog','-o','json']}));
  expect(unpaid.exitCode).toBe(1);expect(unpaid.json.error.code).toBe('PAYMENT_REQUIRED');
  expect((await page.evaluate(()=>window.walletCalls)).map(x=>x.method)).toEqual(['eth_requestAccounts','eth_chainId','eth_chainId','eth_accounts','personal_sign']);
  expect(await page.evaluate(()=>({local:localStorage.length,session:sessionStorage.length}))).toEqual({local:0,session:0});
  await page.reload();await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await expect(page.locator('#wallet-status')).toContainText('No wallet connected');
});

test('mismatched sign-in messages never reach the wallet',async({page})=>{
  await setup(page,{badChallenge:true});
  await page.getByRole('button',{name:'Connect wallet',exact:true}).click();
  await page.getByRole('button',{name:'Test wallet Base / EVM'}).click();
  await expect(page.locator('#wallet-error')).toContainText('Unexpected sign-in message');
  expect((await page.evaluate(()=>window.walletCalls)).some(x=>x.method==='personal_sign')).toBe(false);
});

test('wallet changes clear credentials and redirects cannot carry tokens elsewhere',async({page})=>{
  await setup(page);await login(page);
  let externalRequests=0;
  await page.route('https://evil.example/**',route=>{externalRequests++;return route.abort();});
  await page.route(origin+'/api/v1/perpetuals/carry**',route=>route.fulfill({status:307,headers:{location:'https://evil.example/steal','access-control-allow-origin':'*'}}));
  const result=await page.evaluate(()=>window.laevitasTerminal.run({args:['perps','carry','BTC-PERPETUAL','-o','json']}));
  expect(result.exitCode).toBe(1);expect(externalRequests).toBe(0);
  await page.evaluate(()=>window.emitWallet('accountsChanged'));
  await expect(page.locator('#wallet-status')).toContainText('No wallet connected');
  const noSession=await page.evaluate(()=>window.laevitasTerminal.run({args:['perps','carry','BTC-PERPETUAL','-o','json']}));
  expect(noSession.exitCode).toBe(1);expect(noSession.stderr).toContain('Connect your browser wallet');
});

test('mobile commands remain usable with no horizontal overflow',async({page})=>{
  await page.setViewportSize({width:390,height:844});await setup(page);
  await page.getByRole('button',{name:'Try free sample',exact:true}).click();
  await expect(page.locator('#output')).toContainText('synthetic');
  expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBe(true);
  await page.screenshot({path:'artifacts/mobile.png',fullPage:true});
});

test('Solana Wallet Standard signs only the checked message and uses the same credits',async({page})=>{
  const calls=await setup(page,{walletKind:'solana'});await login(page,'Test Solana wallet Solana');
  const result=await page.evaluate(()=>window.laevitasTerminal.run({args:['agent','balance']}));
  expect(result.json.data.creditsRemaining).toBe(1000);
  expect(calls.find(x=>x.path.endsWith('/credits')).headers.authorization).toBe('Bearer '+token);
  expect((await page.evaluate(()=>window.walletCalls)).map(x=>x.method)).toEqual(['connect','signMessage']);
  await expect(page.locator('#wallet-status')).toContainText('Solana');
});

test('logout help has no side effects; logout with global flags clears the tab and its Worker',async({page})=>{
  await setup(page);await login(page);
  await page.evaluate(()=>window.laevitasTerminal.run({args:['agent','logout','--help']}));
  await expect(page.locator('#wallet-status')).toContainText('Wallet verified');
  await page.evaluate(()=>window.laevitasTerminal.run({args:['-o','json','agent','logout']}));
  await expect(page.locator('#wallet-status')).toContainText('No wallet connected');
  // A new deployment cannot replace the runtime used by an open tab.
  await page.route('**/worker.js',route=>route.fulfill({body:'throw new Error("new incompatible release")',contentType:'text/javascript'}));
  const sample=await page.evaluate(()=>window.laevitasTerminal.run({args:['agent','sample']}));
  expect(sample.exitCode).toBe(0);
});

test('cancelled claims never reach the API; session expiry clears tab credentials',async({page})=>{
  const calls=await setup(page,{sessionLifetime:1500});
  await page.evaluate(()=>{window.claimResult=window.laevitasTerminal.run({args:['agent','claim']});});
  await expect(page.getByRole('dialog')).toBeVisible();
  await page.getByRole('button',{name:'Close wallet selection'}).click();
  expect((await page.evaluate(()=>window.claimResult)).exitCode).toBe(1);
  expect(calls.some(x=>x.path.endsWith('/credits/claim'))).toBe(false);
  await login(page);
  await expect(page.locator('#wallet-status')).toContainText('No wallet connected',{timeout:5000});
  const data=await page.evaluate(()=>window.laevitasTerminal.run({args:['perps','carry','BTC-PERPETUAL']}));
  expect(data.exitCode).toBe(1);expect(data.stderr).toContain('Connect your browser wallet');
});

test('OAuth PKCE login -> /oauth/callback -> whoami -> REST Bearer -> ask -> logout full flow',async({page,context})=>{
  const oauthAccessToken='lvt_oauth_secret_access_token_xyz987';
  const backendOrigin='https://be.devitas.ch';
  await context.addCookies([{name:'unrelated-dashboard-cookie',value:'private-fixture',domain:'apiv2.devitas.ch',path:'/'}]);

  let capturedAuthorize=null;
  let tokenForm=null;
  let revokeForm=null;
  let callbackHeaders=null;
  let callbackStatus=0;
  let prodApiHits=0;
  let prodBackendHits=0;
  const apiCalls=[];

  page.on('response',resp=>{
    const u=new URL(resp.url());
    if(u.pathname==='/oauth/callback') {
      callbackStatus=resp.status();
      callbackHeaders=resp.headers();
    }
  });

  const corsHeaders={
    'access-control-allow-origin':'*',
    'access-control-allow-methods':'GET, POST, OPTIONS',
    'access-control-allow-headers':'authorization, content-type, x-credit-token',
  };

  await page.route(origin+'/**',async route=>{
    const req=route.request(), u=new URL(req.url()), pathname=u.pathname;
    if(req.method()==='OPTIONS') {
      await route.fulfill({status:204,headers:corsHeaders});
      return;
    }
    apiCalls.push({path:pathname,method:req.method(),headers:req.headers()});
    if(pathname==='/.well-known/oauth-authorization-server') {
      await route.fulfill({
        status:200,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({
          issuer:origin,
          authorization_endpoint:origin+'/oauth/authorize',
          token_endpoint:origin+'/oauth/token',
          revocation_endpoint:origin+'/oauth/revoke',
          userinfo_endpoint:origin+'/oauth/userinfo',
        }),
      });
      return;
    }
    if(pathname==='/oauth/authorize') {
      capturedAuthorize=Object.fromEntries(u.searchParams.entries());
      const redirectBack=`${capturedAuthorize.redirect_uri}?code=test-auth-code-001&state=${encodeURIComponent(capturedAuthorize.state)}`;
      await route.fulfill({status:302,headers:{location:redirectBack}});
      return;
    }
    if(pathname==='/oauth/token') {
      tokenForm=Object.fromEntries(new URLSearchParams(req.postData()||'').entries());
      expect(req.headers().cookie).toBeUndefined();
      await route.fulfill({
        status:200,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({access_token:oauthAccessToken,token_type:'Bearer',expires_in:3600,scope:'read ask'}),
      });
      return;
    }
    if(pathname==='/oauth/userinfo') {
      expect(req.headers().authorization).toBe('Bearer '+oauthAccessToken);
      expect(req.headers().cookie).toBeUndefined();
      await route.fulfill({
        status:200,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({sub:'usr-42',email:'trader@laevitas.ch',plan:'pro',scopes:['read','ask'],history_months:12,has_api_access:true}),
      });
      return;
    }
    if(pathname==='/oauth/revoke') {
      revokeForm=Object.fromEntries(new URLSearchParams(req.postData()||'').entries());
      expect(req.headers().cookie).toBeUndefined();
      await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:'{}'});
      return;
    }
    if(pathname.endsWith('/perpetuals/carry')) {
      await route.fulfill({
        status:200,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({data:[{instrument_name:'BTC-PERPETUAL',funding_rate_close:0.0001}]}),
      });
      return;
    }
    if(pathname.endsWith('/options/catalog')) {
      await route.fulfill({
        status:402,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({error:'payment_required',x402Version:2}),
      });
      return;
    }
    await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:'{}'});
  });

  await page.route(backendOrigin+'/**',async route=>{
    const req=route.request(), pathname=new URL(req.url()).pathname;
    if(req.method()==='OPTIONS') {
      await route.fulfill({status:204,headers:corsHeaders});
      return;
    }
    expect(req.headers().authorization).toBe('Bearer '+oauthAccessToken);
    expect(req.headers().cookie).toBeUndefined();
    if(pathname==='/assistant/agents') {
      await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:JSON.stringify([{id:'agent-1',is_default:true}])});
      return;
    }
    if(pathname==='/assistant/sessions') {
      await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:JSON.stringify({id:'sess-1'})});
      return;
    }
    if(pathname==='/assistant/sessions/sess-1/messages') {
      await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:JSON.stringify({run_id:'run-1',answer:'BTC funding is +0.01%.',status:'done'})});
      return;
    }
    await route.fulfill({status:404,contentType:'application/json',headers:corsHeaders,body:'{}'});
  });
  await page.route('https://apiv2.laevitas.ch/**',async route=>{prodApiHits++;await route.abort();});
  await page.route('https://be.laevitas.ch/**',async route=>{prodBackendHits++;await route.abort();});

  await page.goto('/');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  await page.fill('#command','login');
  await Promise.all([
    page.waitForResponse(r=>r.url()===origin+'/oauth/userinfo'&&r.request().method()==='GET'),
    page.press('#command','Enter'),
  ]);
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  // 1. Verify /oauth/authorize PKCE S256 + state parameters
  expect(capturedAuthorize).toBeTruthy();
  expect(capturedAuthorize.response_type).toBe('code');
  expect(capturedAuthorize.client_id).toBe('laevitas-terminal');
  expect(capturedAuthorize.redirect_uri).toBe('http://127.0.0.1:4173/oauth/callback');
  expect(capturedAuthorize.scope).toBe('read ask');
  expect(capturedAuthorize.code_challenge_method).toBe('S256');
  expect(capturedAuthorize.code_challenge.length).toBeGreaterThan(30);
  expect(capturedAuthorize.state.length).toBeGreaterThan(30);

  // 2. Verify /oauth/callback headers + strict CSP + no-store + immediate URL scrub
  expect(callbackStatus).toBe(200);
  expect(callbackHeaders['cache-control']).toBe('no-store');
  expect(callbackHeaders['x-frame-options']).toBe('DENY');
  expect(callbackHeaders['referrer-policy']).toBe('no-referrer');
  expect(callbackHeaders['x-content-type-options']).toBe('nosniff');
  expect(callbackHeaders['content-security-policy']).toContain("frame-ancestors 'none'");
  const afterUrl=new URL(page.url());
  expect(afterUrl.pathname).toBe('/');
  expect(afterUrl.search).toBe('');

  // 3. Verify /oauth/token PKCE verifier matches S256 challenge
  expect(tokenForm).toBeTruthy();
  expect(tokenForm.grant_type).toBe('authorization_code');
  expect(tokenForm.client_id).toBe('laevitas-terminal');
  expect(tokenForm.code).toBe('test-auth-code-001');
  expect(tokenForm.redirect_uri).toBe('http://127.0.0.1:4173/oauth/callback');
  const expectedChallenge=createHash('sha256').update(tokenForm.code_verifier).digest('base64url');
  expect(expectedChallenge).toBe(capturedAuthorize.code_challenge);

  // 4. Verify terminal confirmation, token non-disclosure, and sessionStorage-only storage (NEVER localStorage!)
  await expect(page.locator('#output')).toContainText('✓ Signed in as trader@laevitas.ch (pro)');
  expect(await page.locator('#output').textContent()).not.toContain(oauthAccessToken);
  const storageState=await page.evaluate(()=>({
    localLen:localStorage.length,
    hasPending:sessionStorage.getItem('laevitas.oauth.pending')!==null,
    hasSession:sessionStorage.getItem('laevitas.oauth.session')!==null,
  }));
  expect(storageState).toEqual({localLen:0,hasPending:false,hasSession:true});

  // 5. Verify `whoami` in WASM
  const whoami=await page.evaluate(()=>window.laevitasTerminal.run({args:['whoami']}));
  expect(whoami.exitCode).toBe(0);
  expect(whoami.json.data.auth_method).toBe('oauth');
  expect(whoami.json.data.email).toBe('trader@laevitas.ch');
  expect(whoami.json.data.plan).toBe('pro');
  expect(whoami.json.data.history_months).toBe(12);
  expect(whoami.json.data.has_api_access).toBe(true);
  expect(whoami.json.data.scopes).toEqual(['read','ask']);
  expect(whoami.stdout).not.toContain(oauthAccessToken);
  expect(whoami.stderr).not.toContain(oauthAccessToken);

  // 6. Verify REST data command uses OAuth Bearer token (no x-credit-token, no cookie)
  const carry=await page.evaluate(()=>window.laevitasTerminal.run({args:['perps','carry','BTC-PERPETUAL','-p','1h','-n','1','-o','json']}));
  expect(carry.exitCode).toBe(0);
  expect(carry.json.success).toBe(true);
  const carryReq=apiCalls.find(c=>c.path.endsWith('/perpetuals/carry'));
  expect(carryReq.headers.authorization).toBe('Bearer '+oauthAccessToken);
  expect(carryReq.headers['x-credit-token']).toBeUndefined();
  expect(carryReq.headers.cookie).toBeUndefined();

  // 7. Verify 402 in OAuth mode has ZERO x402 fallback
  const unpaid=await page.evaluate(()=>window.laevitasTerminal.run({args:['options','catalog','-o','json']}));
  expect(unpaid.exitCode).toBe(1);
  expect(unpaid.stdout+unpaid.stderr).not.toContain(oauthAccessToken);

  // 8. Verify interactive `ask` works and prod origins are refused on loopback
  await page.fill('#command','ask "What is BTC funding?" -o json');
  await Promise.all([
    page.waitForResponse(r=>r.url()===backendOrigin+'/assistant/sessions/sess-1/messages'&&r.request().method()==='POST'),
    page.press('#command','Enter'),
  ]);
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await expect(page.locator('#output')).toContainText('BTC funding is +0.01%.');

  // Strict env pinning: loopback terminal refuses prod apiv2.laevitas.ch and be.laevitas.ch
  const crossBaseErr=await page.evaluate(async()=>{
    try { await window.laevitasTerminal.run({args:['login','--base-url','https://apiv2.laevitas.ch']}); return ''; }
    catch (e) { return e.message; }
  });
  expect(crossBaseErr).toContain('Refused --base-url');
  expect(prodApiHits).toBe(0);

  await page.fill('#command','ask --backend-url https://be.laevitas.ch "Cross env test" -o json');
  await page.press('#command','Enter');
  await expect(page.locator('#output')).toContainText('Refused --backend-url');
  expect(prodBackendHits).toBe(0);

  // 9. Verify `logout` revokes token and clears sessionStorage + worker memory
  const logoutRes=await page.evaluate(()=>window.laevitasTerminal.run({args:['logout']}));
  expect(logoutRes.exitCode).toBe(0);
  expect(logoutRes.json.data.logged_out).toBe(true);
  expect(logoutRes.json.data.remote_revoked).toBe(true);
  expect(revokeForm).toBeTruthy();
  expect(revokeForm.token).toBe(oauthAccessToken);
  expect(revokeForm.client_id).toBe('laevitas-terminal');
  expect(await page.evaluate(()=>({local:localStorage.length,session:sessionStorage.length}))).toEqual({local:0,session:0});

  const afterLogout=await page.evaluate(()=>window.laevitasTerminal.run({args:['whoami']}));
  expect(afterLogout.exitCode).toBe(1);
});

test('OAuth callback rejects mismatched state, scrubs URL, and never contacts /oauth/token',async({page})=>{
  let tokenHits=0;
  await page.route(origin+'/**',async route=>{
    const pathname=new URL(route.request().url()).pathname;
    if(pathname==='/oauth/token') tokenHits++;
    await route.fulfill({status:200,contentType:'application/json',headers:{'access-control-allow-origin':'*'},body:'{}'});
  });

  await page.goto('/');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await page.evaluate(()=>{
    sessionStorage.setItem('laevitas.oauth.pending',JSON.stringify({
      codeVerifier:'v'.repeat(43),
      state:'expected-state-value-1234567890',
      oauthOrigin:'https://apiv2.devitas.ch',
      redirectUri:'http://127.0.0.1:4173/oauth/callback',
      createdAt:Date.now(),
    }));
  });

  await page.goto('/oauth/callback?code=evil-code&state=mismatched-state');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  const scrubbed=new URL(page.url());
  expect(scrubbed.pathname).toBe('/');
  expect(scrubbed.search).toBe('');
  expect(tokenHits).toBe(0);
  await expect(page.locator('#output')).toContainText('OAuth state mismatch');
  expect(await page.evaluate(()=>({local:localStorage.length,session:sessionStorage.length}))).toEqual({local:0,session:0});
});

test('forged ?error= callback ignores attacker text and preserves an active OAuth session',async({page})=>{
  const activeToken='lvt_active_session_token_keep_me';
  const corsHeaders={
    'access-control-allow-origin':'*',
    'access-control-allow-methods':'GET, POST, OPTIONS',
    'access-control-allow-headers':'authorization, content-type',
  };
  await page.route(origin+'/**',async route=>{
    const req=route.request(), pathname=new URL(req.url()).pathname;
    if(req.method()==='OPTIONS') { await route.fulfill({status:204,headers:corsHeaders}); return; }
    if(pathname==='/oauth/userinfo') {
      await route.fulfill({
        status:200,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({sub:'usr-keep',email:'keep@laevitas.ch',plan:'pro',scopes:['read','ask'],history_months:null,has_api_access:true}),
      });
      return;
    }
    await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:'{}'});
  });

  await page.goto('/');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await page.evaluate(tok=>{
    sessionStorage.setItem('laevitas.oauth.session',JSON.stringify({
      origin:'https://apiv2.devitas.ch',
      client_id:'laevitas-terminal',
      access_token:tok,
      scope:'read ask',
      expires_at:new Date(Date.now()+3600000).toISOString(),
      email:'keep@laevitas.ch',
      plan:'pro',
    }));
  },activeToken);

  await page.goto('/oauth/callback?error=access_denied&error_description=Visit+evil.example+now&state=forged');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  const scrubbed=new URL(page.url());
  expect(scrubbed.pathname).toBe('/');
  expect(scrubbed.search).toBe('');
  const outText=await page.locator('#output').textContent();
  expect(outText).toContain('No pending OAuth sign-in');
  expect(outText).not.toContain('evil.example');
  await expect(page.locator('#account-status')).toContainText('keep@laevitas.ch');

  const whoami=await page.evaluate(()=>window.laevitasTerminal.run({args:['whoami']}));
  expect(whoami.exitCode).toBe(0);
  expect(whoami.json.data.email).toBe('keep@laevitas.ch');

  // L4: --no-browser and --device are rejected cleanly in browser mode.
  const noBrowser=await page.evaluate(()=>window.laevitasTerminal.run({args:['login','--no-browser','-o','json']}));
  expect(noBrowser.exitCode).toBe(1);
  expect(noBrowser.json.error.code).toBe('INVALID_ARGS');
  const device=await page.evaluate(()=>window.laevitasTerminal.run({args:['login','--device','-o','json']}));
  expect(device.exitCode).toBe(1);
  expect(device.json.error.code).toBe('INVALID_ARGS');
});

test('laevitas ask streams real text/event-stream SSE frames and sanitizes definition steps in WASM',async({page})=>{
  const sseToken='lvt_sse_access_token_xyz';
  const backendOrigin='https://be.devitas.ch';
  const corsHeaders={
    'access-control-allow-origin':'*',
    'access-control-allow-methods':'GET, POST, OPTIONS',
    'access-control-allow-headers':'authorization, content-type',
  };
  await page.route(backendOrigin+'/**',async route=>{
    const req=route.request(), pathname=new URL(req.url()).pathname;
    if(req.method()==='OPTIONS') { await route.fulfill({status:204,headers:corsHeaders}); return; }
    expect(req.headers().authorization).toBe('Bearer '+sseToken);
    if(pathname==='/assistant/agents') {
      await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:JSON.stringify([{id:'agent-sse',is_default:true}])});
      return;
    }
    if(pathname==='/assistant/sessions') {
      await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:JSON.stringify({id:'sess-sse'})});
      return;
    }
    if(pathname==='/assistant/sessions/sess-sse/messages') {
      const sseBody=[
        'event: run.started',
        'data: {"run_id":"run-sse-1","agent_id":"agent-sse","session_id":"sess-sse"}',
        '',
        'event: tool.started',
        'data: {"call_id":"c1","name":"lookup_metric_ontology","label":"Ontology lookup","detail":"metric:btc_iv_30d"}',
        '',
        'event: tool.finished',
        'data: {"call_id":"c1","status":"completed"}',
        '',
        'event: text.delta',
        'data: {"text":"BTC 30d IV is 52.4% "}',
        '',
        'event: text.delta',
        'data: {"text":"vs 48.1% RV."}',
        '',
        'event: run.finished',
        'data: {"run_id":"run-sse-1","status":"done"}',
        '',
      ].join('\n');
      await route.fulfill({
        status:200,
        headers:{...corsHeaders,'content-type':'text/event-stream; charset=utf-8'},
        body:sseBody,
      });
      return;
    }
    await route.fulfill({status:404,contentType:'application/json',headers:corsHeaders,body:'{}'});
  });

  await page.goto('/');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await page.evaluate(tok=>{
    sessionStorage.setItem('laevitas.oauth.session',JSON.stringify({
      origin:'https://apiv2.devitas.ch',
      client_id:'laevitas-terminal',
      access_token:tok,
      scope:'read ask',
      expires_at:new Date(Date.now()+3600000).toISOString(),
      email:'sse@laevitas.ch',
      plan:'pro',
    }));
  },sseToken);
  await page.reload();
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  await page.fill('#command','ask "Compare BTC 30d IV vs RV" -o json');
  await Promise.all([
    page.waitForResponse(r=>r.url()===backendOrigin+'/assistant/sessions/sess-sse/messages'&&r.request().method()==='POST'),
    page.locator('#run').click(),
  ]);
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await expect(page.locator('#output')).toContainText('BTC 30d IV is 52.4% vs 48.1% RV.');

  const lastPre=await page.locator('#output .entry pre').last().textContent();
  const parsed=JSON.parse(lastPre);
  expect(parsed.success).toBe(true);
  expect(parsed.data.run_id).toBe('run-sse-1');
  expect(parsed.data.session_id).toBe('sess-sse');
  expect(parsed.data.status).toBe('done');
  expect(parsed.data.answer).toBe('BTC 30d IV is 52.4% vs 48.1% RV.');
  expect(parsed.data.steps).toEqual([{label:'Checking definitions',status:'completed'}]);
  expect(lastPre).not.toContain('ontology');
  expect(lastPre).not.toContain('metric:');
});

test('signing out during an active command stops the worker and immediately unlocks UI controls',async({page})=>{
  const tok='lvt_inflight_signout_token';
  const corsHeaders={
    'access-control-allow-origin':'*',
    'access-control-allow-methods':'GET, POST, OPTIONS',
    'access-control-allow-headers':'authorization, content-type',
  };
  let releaseCarry=null;
  await page.route(origin+'/**',async route=>{
    const req=route.request(), pathname=new URL(req.url()).pathname;
    if(req.method()==='OPTIONS') { await route.fulfill({status:204,headers:corsHeaders}); return; }
    if(pathname.endsWith('/perpetuals/carry')) {
      await new Promise(resolve=>{releaseCarry=resolve;});
      await route.abort().catch(()=>{});
      return;
    }
    if(pathname==='/oauth/revoke') {
      await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:'{}'});
      return;
    }
    await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:'{}'});
  });

  await page.goto('/');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await page.evaluate(t=>{
    sessionStorage.setItem('laevitas.oauth.session',JSON.stringify({
      origin:'https://apiv2.devitas.ch',
      client_id:'laevitas-terminal',
      access_token:t,
      scope:'read ask',
      expires_at:new Date(Date.now()+3600000).toISOString(),
      email:'active@laevitas.ch',
      plan:'pro',
    }));
  },tok);
  await page.reload();
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  await page.fill('#command','perps carry BTC-PERPETUAL');
  await page.press('#command','Enter');
  await expect(page.locator('#command')).toBeDisabled({timeout:5000});
  await expect(page.locator('#stop')).toBeEnabled({timeout:5000});

  await page.locator('#account-login').click();
  await expect(page.locator('#command')).toBeEnabled({timeout:5000});
  await expect(page.locator('#run')).toBeEnabled({timeout:5000});
  await expect(page.locator('#stop')).toBeDisabled({timeout:5000});
  await expect(page.locator('#account-login')).toHaveText('Sign in');
  expect(await page.evaluate(()=>({local:localStorage.length,session:sessionStorage.length}))).toEqual({local:0,session:0});
  releaseCarry?.();
});

test('terminal.laevitas.ch refuses dev origins and terminal.devitas.ch refuses prod origins in browser',async({page,request})=>{
  for(const [host,blockedApi,blockedBackend] of [
    ['https://terminal.laevitas.ch','https://apiv2.devitas.ch','https://be.devitas.ch'],
    ['https://terminal.devitas.ch','https://apiv2.laevitas.ch','https://be.laevitas.ch'],
  ]) {
    let blockedHits=0;
    await page.route(host+'/**',async route=>{
      const u=new URL(route.request().url());
      const upstream=await request.get('http://127.0.0.1:4173'+u.pathname+u.search);
      await route.fulfill({
        status:upstream.status(),
        headers:upstream.headers(),
        body:await upstream.body(),
      });
    });
    await page.route(blockedApi+'/**',async route=>{blockedHits++;await route.abort();});
    await page.route(blockedBackend+'/**',async route=>{blockedHits++;await route.abort();});

    await page.goto(host+'/');
    await expect(page.locator('#command')).toBeEnabled({timeout:45000});

    const baseErr=await page.evaluate(async bad=>{
      try { await window.laevitasTerminal.run({args:['login','--base-url',bad]}); return ''; }
      catch (e) { return e.message; }
    },blockedApi);
    expect(baseErr).toContain('Refused --base-url');

    await page.fill('#command',`ask --backend-url ${blockedBackend} "cross env" -o json`);
    await page.press('#command','Enter');
    await expect(page.locator('#output')).toContainText('Refused --backend-url');
    expect(blockedHits).toBe(0);

    await page.unrouteAll({behavior:'ignoreErrors'});
  }
});

test('window.laevitasTerminal.run and synthetic DOM events refuse untrusted ask without user approval',async({page})=>{
  let backendHits=0;
  await page.route('https://be.devitas.ch/**',async route=>{backendHits++;await route.abort();});
  // Playwright's CDP Runtime.evaluate sets userGesture=true by default; pin userActivation
  // to inactive in the first check to simulate a background/programmatic script without user interaction.
  await page.addInitScript(()=>{
    Object.defineProperty(navigator,'userActivation',{
      value:Object.freeze({isActive:false,hasBeenActive:false}),
      configurable:true,
    });
    sessionStorage.setItem('laevitas.oauth.session',JSON.stringify({
      origin:'https://apiv2.devitas.ch',
      client_id:'laevitas-terminal',
      access_token:'lvt_gesture_guard_token',
      scope:'read ask',
      expires_at:new Date(Date.now()+3600000).toISOString(),
      email:'gesture@laevitas.ch',
      plan:'pro',
    }));
  });

  await page.goto('/');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  // 1. Programmatic window.laevitasTerminal.run without user gesture is refused.
  const res=await page.evaluate(async()=>{
    let strErr='', objErr='';
    try { await window.laevitasTerminal.run('ask "Programmatic ask"'); }
    catch (e) { strErr=String(e?.message||e); }
    try { await window.laevitasTerminal.run({args:['ask','Programmatic ask']}); }
    catch (e) { objErr=String(e?.message||e); }
    return {active:Boolean(navigator.userActivation?.isActive),strErr,objErr};
  });
  expect(res.active).toBe(false);
  expect(res.strErr).toContain('requires a direct user action');
  expect(res.objErr).toContain('requires a direct user action');

  // 2. Synthetic untrusted DOM submit event for `ask` is refused (event.isTrusted === false).
  await page.evaluate(()=>{
    const input=document.getElementById('command');
    const form=document.getElementById('command-form');
    input.value='ask "Synthetic submit ask"';
    form.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));
  });
  await expect(page.locator('#output')).toContainText('requires a trusted user action');

  // 3. Even when userActivation is active, external window.laevitasTerminal.run('ask ...') requires explicit confirm.
  page.once('dialog',dialog=>dialog.dismiss());
  const cancelledErr=await page.evaluate(async()=>{
    Object.defineProperty(navigator,'userActivation',{
      value:Object.freeze({isActive:true,hasBeenActive:true}),
      configurable:true,
    });
    try { await window.laevitasTerminal.run('ask "Unconfirmed ask"'); return ''; }
    catch (e) { return String(e?.message||e); }
  });
  expect(cancelledErr).toContain('cancelled by the user');
  expect(backendHits).toBe(0);
});

test('browser login negotiates scope without ask and laevitas ask fails cleanly without clearing session',async({page})=>{
  const oauthAccessToken='lvt_prod_no_ask_scope_token';
  const backendOrigin='https://be.devitas.ch';
  const corsHeaders={
    'access-control-allow-origin':'*',
    'access-control-allow-methods':'GET, POST, OPTIONS',
    'access-control-allow-headers':'authorization, content-type',
  };
  let capturedAuthorize=null;
  let backendHits=0;

  await page.route(origin+'/**',async route=>{
    const req=route.request(), u=new URL(req.url()), pathname=u.pathname;
    if(req.method()==='OPTIONS') { await route.fulfill({status:204,headers:corsHeaders}); return; }
    if(pathname==='/.well-known/oauth-authorization-server') {
      await route.fulfill({
        status:200,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({
          issuer:origin,
          authorization_endpoint:origin+'/oauth/authorize',
          token_endpoint:origin+'/oauth/token',
          revocation_endpoint:origin+'/oauth/revoke',
          userinfo_endpoint:origin+'/oauth/userinfo',
          scopes_supported:['read','mcp:tools','offline_access'],
        }),
      });
      return;
    }
    if(pathname==='/oauth/authorize') {
      capturedAuthorize=Object.fromEntries(u.searchParams.entries());
      const redirectBack=`${capturedAuthorize.redirect_uri}?code=prod-no-ask-code&state=${encodeURIComponent(capturedAuthorize.state)}`;
      await route.fulfill({status:302,headers:{location:redirectBack}});
      return;
    }
    if(pathname==='/oauth/token') {
      await route.fulfill({
        status:200,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({access_token:oauthAccessToken,token_type:'Bearer',expires_in:3600,scope:'read'}),
      });
      return;
    }
    if(pathname==='/oauth/userinfo') {
      await route.fulfill({
        status:200,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify({sub:'usr-no-ask',email:'read-only@laevitas.ch',plan:'pro',scopes:['read'],history_months:12,has_api_access:true}),
      });
      return;
    }
    await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:'{}'});
  });

  await page.route(backendOrigin+'/**',async route=>{
    backendHits++;
    await route.abort();
  });

  await page.goto('/');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  await page.fill('#command','login');
  await Promise.all([
    page.waitForResponse(r=>r.url()===origin+'/oauth/userinfo'&&r.request().method()==='GET'),
    page.press('#command','Enter'),
  ]);
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  expect(capturedAuthorize).toBeTruthy();
  expect(capturedAuthorize.scope).toBe('read');

  await page.fill('#command','ask "Where is BTC gamma flip?"');
  await page.press('#command','Enter');
  await expect(page.locator('#output')).toContainText("The assistant is not available in the command line tool yet.",{timeout:45000});
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});

  const outText=await page.locator('#output').textContent();
  expect(outText.toLowerCase()).not.toContain('log in again');
  expect(outText.toLowerCase()).not.toContain('laevitas login');
  expect(backendHits).toBe(0);

  // Active OAuth session must remain intact for normal data commands and whoami.
  const whoami=await page.evaluate(()=>window.laevitasTerminal.run({args:['whoami']}));
  expect(whoami.exitCode).toBe(0);
  expect(whoami.json.data.email).toBe('read-only@laevitas.ch');
  expect(whoami.json.data.scopes).toEqual(['read']);
});

test('welcome text shows ask example only when OAuth discovery advertises the ask scope',async({page})=>{
  const corsHeaders={
    'access-control-allow-origin':'*',
    'access-control-allow-methods':'GET, OPTIONS',
    'access-control-allow-headers':'accept, content-type',
  };
  let discoveryResponse={status:200,body:{
    issuer:origin,
    authorization_endpoint:origin+'/oauth/authorize',
    token_endpoint:origin+'/oauth/token',
    revocation_endpoint:origin+'/oauth/revoke',
    userinfo_endpoint:origin+'/oauth/userinfo',
    scopes_supported:['read','mcp:tools','ask','offline_access'],
  }};
  await page.route(origin+'/**',async route=>{
    const req=route.request(), pathname=new URL(req.url()).pathname;
    if(req.method()==='OPTIONS') { await route.fulfill({status:204,headers:corsHeaders}); return; }
    if(pathname==='/.well-known/oauth-authorization-server') {
      await route.fulfill({
        status:discoveryResponse.status,
        contentType:'application/json',
        headers:corsHeaders,
        body:JSON.stringify(discoveryResponse.body),
      });
      return;
    }
    await route.fulfill({status:200,contentType:'application/json',headers:corsHeaders,body:'{}'});
  });

  // Case A: login server advertises `ask` scope -> welcome text includes the `ask "..."` example.
  await page.goto('/');
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await expect(page.locator('#output')).toContainText('Welcome to Laevitas Terminal.');
  await expect(page.locator('#output')).toContainText('Try: login');
  await expect(page.locator('#output')).toContainText('agent catalog');
  await expect(page.locator('#output')).toContainText('ask "What is BTC perp funding right now?"');

  // Case B: login server omits `ask` from scopes_supported (e.g. production) -> welcome text hides the `ask "..."` example.
  discoveryResponse={status:200,body:{
    issuer:origin,
    authorization_endpoint:origin+'/oauth/authorize',
    token_endpoint:origin+'/oauth/token',
    revocation_endpoint:origin+'/oauth/revoke',
    userinfo_endpoint:origin+'/oauth/userinfo',
    scopes_supported:['read','mcp:tools','offline_access'],
  }};
  await page.reload();
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await expect(page.locator('#output')).toContainText('Welcome to Laevitas Terminal.');
  await expect(page.locator('#output')).toContainText('Try: login');
  await expect(page.locator('#output')).toContainText('agent catalog');
  await expect(page.locator('#output')).not.toContainText('ask "What is BTC perp funding right now?"');
  await expect(page.locator('#output')).not.toContainText('ask "');

  // Fail closed: discovery failure hides the `ask "..."` example and still loads the terminal cleanly.
  discoveryResponse={status:500,body:{error:'server_error'}};
  await page.reload();
  await expect(page.locator('#command')).toBeEnabled({timeout:45000});
  await expect(page.locator('#output')).toContainText('Welcome to Laevitas Terminal.');
  await expect(page.locator('#output')).not.toContainText('ask "');
});
