set -e
cert=$(openssl s_client -connect ${host}:443 -servername ${host} </dev/null | openssl x509)

if ! echo "$cert" | openssl x509 -noout -checkend $((14 * 24 * 60 * 60)); then
  call-agent "The certificate of ${host} is about to expire: $(echo "$cert" | openssl x509 -noout -enddate)"
fi
