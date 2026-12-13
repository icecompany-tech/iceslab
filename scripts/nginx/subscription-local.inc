# Only for the shared loopback namespace in docker-compose.go.yml.
proxy_pass http://127.0.0.1:3100;
proxy_set_header Host $host;
proxy_set_header Cookie "";
proxy_set_header Authorization "";
proxy_set_header Proxy-Authorization "";
proxy_set_header Referer "";
proxy_hide_header Cache-Control;
add_header Cache-Control "private, no-store" always;
