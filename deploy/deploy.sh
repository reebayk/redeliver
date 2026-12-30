#!/bin/sh
set -eu

# Deploy Redeliver production stack (intended to be run on the host via AWS SSM).
# Usage: deploy/deploy.sh <40-char-lowercase-git-sha>

if [ "$#" -ne 1 ]; then
	echo "error: usage: $0 <40-char-git-sha>" >&2
	exit 1
fi

IMAGE_TAG=$1

if [ "${#IMAGE_TAG}" -ne 40 ]; then
	echo "error: IMAGE_TAG must be a 40-character lowercase hexadecimal Git commit SHA" >&2
	exit 1
fi

case "$IMAGE_TAG" in
	*[!0-9a-f]*)
		echo "error: IMAGE_TAG must be a 40-character lowercase hexadecimal Git commit SHA" >&2
		exit 1
		;;
esac

case "$0" in
	-*) SCRIPT_DIR=$(dirname "./$0") ;;
	*) SCRIPT_DIR=$(dirname "$0") ;;
esac
SCRIPT_DIR=$(CDPATH= cd "$SCRIPT_DIR" && pwd)
PROJECT_DIR=$(CDPATH= cd "$SCRIPT_DIR/.." && pwd)
COMPOSE_FILE="$SCRIPT_DIR/compose.prod.yml"
ENV_FILE="$PROJECT_DIR/.env"
PROJECT_NAME="redeliver"

if [ ! -f "$COMPOSE_FILE" ]; then
	echo "error: compose file not found: $COMPOSE_FILE" >&2
	exit 1
fi

if [ ! -f "$ENV_FILE" ] || [ ! -r "$ENV_FILE" ]; then
	echo "error: readable .env file not found: $ENV_FILE" >&2
	exit 1
fi

cr=$(printf '\r')

# Inspect .env without executing it or printing any secret values.
has_env_value() {
	key=$1
	found=1
	while IFS= read -r line || [ -n "$line" ]; do
		line=${line%"$cr"}
		case "$line" in
			''|'#'*) continue ;;
			"${key}="*)
				val=${line#*=}
				case "$val" in
					\"*\")
						val=${val#\"}
						val=${val%\"}
						;;
					\'*\')
						val=${val#\'}
						val=${val%\'}
						;;
				esac
				if [ -n "$val" ]; then
					found=0
				else
					found=1
				fi
				;;
		esac
	done < "$ENV_FILE"
	return "$found"
}

missing=0
for required_var in DOMAIN POSTGRES_PASSWORD WEBHOOK_SECRET; do
	if ! has_env_value "$required_var"; then
		echo "error: required variable $required_var is missing or empty in .env" >&2
		missing=1
	fi
done

if [ "$missing" -ne 0 ]; then
	exit 1
fi

export IMAGE_TAG

echo "Deploying Redeliver image tag $IMAGE_TAG..."
docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" --env-file "$ENV_FILE" pull
docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" --env-file "$ENV_FILE" up -d --remove-orphans

STORE_CONTAINER_ID=$(docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" --env-file "$ENV_FILE" ps -q store)
if [ -z "$STORE_CONTAINER_ID" ]; then
	echo "error: store container was not created or is not running" >&2
	exit 1
fi

echo "Waiting for store container healthcheck..."
attempt=0
max_attempts=30
health_status="unknown"
while [ "$attempt" -lt "$max_attempts" ]; do
	health_status=$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}missing{{end}}' "$STORE_CONTAINER_ID" 2>/dev/null || echo "error")
	if [ "$health_status" = "healthy" ]; then
		break
	fi
	if [ "$health_status" = "unhealthy" ] || [ "$health_status" = "missing" ] || [ "$health_status" = "error" ]; then
		echo "error: store container health status is '$health_status'" >&2
		exit 1
	fi
	attempt=$((attempt + 1))
	sleep 2
done

if [ "$health_status" != "healthy" ]; then
	echo "error: timed out waiting for store container to become healthy (last status: $health_status)" >&2
	exit 1
fi

echo "Checking store /health endpoint..."
if ! docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" --env-file "$ENV_FILE" exec -T store node -e "fetch('http://127.0.0.1:3000/health').then(r => process.exit(r.ok ? 0 : 1)).catch(() => process.exit(1))"; then
	echo "error: store /health endpoint check failed" >&2
	exit 1
fi

echo "Deployment succeeded for image tag $IMAGE_TAG."
