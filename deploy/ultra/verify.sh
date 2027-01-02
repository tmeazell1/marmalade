#!/bin/sh
# Checks the public route and, optionally, the local listener. It sends no
# password and changes nothing.
# Usage: sh verify.sh https://HOST/marmalade [PORT]
set -u
url=${1:?usage: sh verify.sh https://HOST/marmalade [PORT]}
url=${url%/}
port=${2:-}
case $url in
    https://*) ;;
    *) echo "The URL must start with https://"; exit 2 ;;
esac
rest=${url#https://}
host=${rest%%/*}
base=${rest#"$host"}
origin="https://$host"
failed=0

expect() { # name wanted got
    if [ "$3" = "$2" ]; then
        echo "ok    $1 ($3)"
    else
        echo "FAIL  $1: expected $2, got $3"
        failed=1
    fi
}

post() { # url [extra curl arguments]
    target=$1
    shift
    curl -sS -o /dev/null -w '%{http_code}' --max-time 20 -X POST \
        -H "Origin: $origin" -H 'Content-Type: application/json' --data '{}' "$@" "$target"
}

page=$(curl -sS --max-time 20 -w '\n%{http_code}' "$url/family")
expect "sign-in page loads" 200 "$(printf '%s\n' "$page" | tail -n 1)"
case $page in
    *"Marmalade family sign in"*) echo "ok    it is Marmalade's page, with no Ultra login in front" ;;
    *) echo "FAIL  the page is not Marmalade's sign-in page"; failed=1 ;;
esac
expect "short address leads to the chat" 303 "$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 "$url/")"

for api in history chat series-confirm reset logout; do
    expect "public $api without sign-in" 401 "$(post "$url/family/api/$api")"
done
expect "public forged cookie" 401 \
    "$(post "$url/family/api/history" -H 'Cookie: marmalade_family_session=forged')"
expect "Nginx replaces a forged client address" 401 \
    "$(post "$url/family/api/history" -H 'X-Marmalade-Client-IP: forged')"
expect "sign-in without the page token" 403 "$(post "$url/family/api/login")"
expect "owner chat API is not published" 404 "$(post "$url/api/chat")"

if [ -n "$port" ]; then
    certificate="$HOME/.config/marmalade/backend.crt"
    listener="marmalade.internal:$port"
    direct="https://$listener$base/family/api/history"
    local_post() {
        post "$direct" --cacert "$certificate" --resolve "$listener:127.0.0.1" "$@"
    }
    expect "local port without sign-in" 401 \
        "$(local_post -H "Host: $host" -H 'X-Marmalade-Client-IP: 127.0.0.1')"
    expect "local port without proxy header" 403 "$(local_post -H "Host: $host")"
    expect "local port with another host name" 403 "$(local_post -H 'X-Marmalade-Client-IP: 127.0.0.1')"
    expect "local port refuses plain HTTP" 400 "$(post "http://127.0.0.1:$port$base/family/api/history")"
fi

if curl -sS -D - -o /dev/null --max-time 20 "$url/family" | grep -qi '^strict-transport-security:'; then
    echo "info  HSTS is already sent"
else
    echo "info  HSTS is not sent (optional; see the Nginx file before adding it)"
fi

if [ "$failed" -eq 0 ]; then
    echo "All checks passed."
else
    echo "Some checks FAILED. Stop the service until they are fixed."
fi
exit "$failed"
