FROM nginx:alpine
COPY plugin/jitsi/bench/web/index.html docker/bench/chromium-stats.js /usr/share/nginx/html/
RUN echo 'server { listen 8080; location / { root /usr/share/nginx/html; } }' > /etc/nginx/conf.d/default.conf
EXPOSE 8080
