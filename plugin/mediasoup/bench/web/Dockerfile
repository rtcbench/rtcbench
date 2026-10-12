FROM rtcbench-mediasoup:latest AS src
FROM nginx:1.27-alpine
RUN apk add --no-cache openssl && \
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 \
    -keyout /etc/nginx/tls.key -out /etc/nginx/tls.crt -days 3650 -nodes \
    -subj "/CN=mediasoup-web"
COPY --from=src /app/public /usr/share/nginx/html
COPY docker/bench/chromium-stats.js /usr/share/nginx/html/
RUN sed -i 's|<head>|<head><script src="/chromium-stats.js"></script>|' /usr/share/nginx/html/index.html && \
    grep -q '/chromium-stats.js' /usr/share/nginx/html/index.html
COPY plugin/mediasoup/bench/web/nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080
CMD ["nginx", "-g", "daemon off;"]
