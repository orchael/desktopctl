#!/bin/bash
# Prepare HTTP-01 in cloud-init. The orchestrator requests issuance after its public probe.
set -euo pipefail
action="${1:?action required}"
domain="${2:?desktop DNS hostname required}"
[[ "$domain" =~ ^[a-z0-9][a-z0-9.-]*[a-z0-9]$ ]] || exit 2
webroot=/var/www/desktopctl-acme
challenges="$webroot/.well-known/acme-challenge"
config=/var/lib/desktopctl-public-novnc
site=/etc/nginx/sites-enabled/novnc

if [[ "$action" == prepare || "$action" == automatic ]]; then
    install -d -m 755 "$challenges"
    # The baked site has its own certificate and, on older AMIs, an HTTP redirect.
    # Enable it again only after installing the managed certificate.
    rm -f "$site" /etc/nginx/sites-enabled/default
    cat >/etc/nginx/conf.d/desktopctl-acme.conf <<'NGINX'
server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name _;
    access_log off;

    location ~ ^/\.well-known/acme-challenge/[A-Za-z0-9_-]+$ {
        root /var/www/desktopctl-acme;
        default_type text/plain;
        try_files $uri =404;
    }
    location / {
        return 404;
    }
}
NGINX
    nginx -t
    systemctl reload-or-restart nginx
    ufw allow 80/tcp
    ufw allow 8443/tcp
    printf '%s\n%s\n' "$domain" "${3:?certificate email required}" >"$config.tmp"
    mv "$config.tmp" "$config"
    if [[ "$action" == prepare ]]; then exit; fi

    # Existing callers publish DNS while cloud-init is running.
    token=$(curl -fsS --max-time 5 -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token)
    public_ip=$(curl -fsS --max-time 5 -H "X-aws-ec2-metadata-token: $token" http://169.254.169.254/latest/meta-data/public-ipv4)
    timeout 600 python3 - "$domain" "$public_ip" <<'PYDNS'
import socket,sys,time
name,expected=sys.argv[1:]
while True:
    try:
        if socket.gethostbyname_ex(name)[2] == [expected]:
            break
    except OSError:
        pass
    time.sleep(5)
PYDNS
fi

case "$action" in
    cleanup|expire|automatic|issue|probe)
        exec 9>/run/lock/desktopctl-public-novnc
        flock -w 120 9
        ;;
esac

if [[ "$action" != automatic ]]; then
    probe="${3:?probe identifier required}"
    [[ "$probe" =~ ^[0-9a-f]{64}$ ]] || exit 2
    file="$challenges/desktopctl-$probe"
    probe_ttl=1200
    probe_age() {
        local created now
        created=$(stat -c %Y -- "$file") || return
        now=$(date +%s) || return
        printf '%s\n' "$((now - created))"
    }
    if [[ "$action" == cleanup ]]; then
        rm -f "$file"
        exit
    fi
    if [[ "$action" == expire ]]; then
        # A timer from an earlier attempt must leave a refreshed file alone.
        if [[ -f "$file" ]] && age=$(probe_age) && (( age >= probe_ttl )); then
            rm -f "$file"
        fi
        exit
    fi
fi

mapfile -t settings <"$config"
[[ "$domain" == "${settings[0]}" ]] || exit 2
case "$action" in
    probe)
        body="${4:?probe body required}"
        [[ "$body" =~ ^[0-9a-f]{64}$ ]] || exit 2
        printf '%s' "$body" >"$file"
        chmod 644 "$file"
        systemd-run --quiet --on-active="${probe_ttl}s" "$0" expire "$domain" "$probe"
        exit
        ;;
    automatic) ;;
    issue)
        test -f "$file"
        age=$(probe_age)
        # The file's root-controlled timestamp survives loss of the transient timer.
        (( age >= 0 && age < probe_ttl ))
        ;;
    *) exit 2 ;;
esac

renewal=(--keep-until-expiring)
case "${4:-production}" in
    staging) server=(--test-cert) ;;
    production)
        server=(--server https://acme-v02.api.letsencrypt.org/directory)
        if [[ -f "/etc/letsencrypt/renewal/$domain.conf" ]] &&
            awk -F ' *= *' '$1 == "server" && $2 ~ /^https:\/\/acme-staging[^/]*[.]letsencrypt[.]org\// {found=1} END {exit !found}' "/etc/letsencrypt/renewal/$domain.conf"; then
            renewal=(--force-renewal)
        fi
        ;;
    *) exit 2 ;;
esac
certbot certonly --webroot -w "$webroot" "${server[@]}" \
  --non-interactive --agree-tos --email "${settings[1]}" --cert-name "$domain" -d "$domain" "${renewal[@]}"
python3 - "$domain" <<'PY'
import json,pathlib,re,sys
name=sys.argv[1]
site=pathlib.Path('/etc/nginx/sites-available/novnc')
s=site.read_text()
# Move the baked vhost to the ports agreed with the firewall and token service.
s=re.sub(
    r"(?m)^([ \t]*listen[ \t]+(?:[^ \t;\r\n]+:)?)(80|443)(?=[ \t;])",
    lambda m: m[1]+{"80":"8080", "443":"8443"}[m[2]],
    s,
)
if not re.search(r"(?m)^[ \t]*listen[ \t]+(?:[^ \t;\r\n]+:)?8443[ \t]+[^;\n]*\bssl\b",s):
    raise SystemExit('Missing public noVNC TLS listener on port 8443')

s=re.sub(r"(server_name\s+)[^;]+;",lambda m:m[1]+name+";",s)
s=re.sub(r'(ssl_certificate\s+)[^;]+;',lambda m:m[1]+f'/etc/letsencrypt/live/{name}/fullchain.pem;',s)
s=re.sub(r'(ssl_certificate_key\s+)[^;]+;',lambda m:m[1]+f'/etc/letsencrypt/live/{name}/privkey.pem;',s)
# Serve the actual installed static client independently of websockify's web root.
static_location="""location /novnc/ {
    auth_request /_auth/verify;
    error_page 401 = @unauthorized;
    alias /usr/share/novnc/;
    index vnc.html;
  }"""
m=re.search(r'location\s+/novnc/\s*\{',s)
if m:
    start=m.start();end=m.end();depth=1
    while depth and end<len(s):
        if s[end]=='{': depth+=1
        elif s[end]=='}': depth-=1
        end+=1
    if depth: raise SystemExit('Invalid nginx location')
    s=s[:start]+static_location+s[end:]
else:
    # Fresh AMIs proxy / to websockify; retain that protected WebSocket route.
    end=s.rfind('}')
    if end<0: raise SystemExit('Missing nginx server block')
    s=s[:end]+static_location+'\n'+s[end:]
if not re.search(r'location\s*=\s*/vnc[.]html\s*\{',s):
    end=s.rfind('}')
    s=s[:end]+"location = /vnc.html { return 302 /novnc/vnc.html$is_args$args; }\n"+s[end:]
if 'location = /access {\n    access_log off;' not in s:
    s=s.replace('location = /access {','location = /access {\n    access_log off;')
site.write_text(s)
p=pathlib.Path('/etc/novnc-auth/config.json');cfg=json.loads(p.read_text());cfg['base_url']=f'https://{name}:8443';p.write_text(json.dumps(cfg))
PY
install -d -m 755 /etc/letsencrypt/renewal-hooks/deploy
cat >/etc/letsencrypt/renewal-hooks/deploy/desktopctl-novnc <<'SH'
#!/bin/sh
set -e
nginx -t
if systemctl is-active --quiet nginx; then
    systemctl reload nginx
fi
SH
chmod 755 /etc/letsencrypt/renewal-hooks/deploy/desktopctl-novnc
ln -sfn /etc/nginx/sites-available/novnc "$site"
nginx -t
systemctl restart novnc-auth
systemctl reload nginx
systemctl enable --now certbot.timer
