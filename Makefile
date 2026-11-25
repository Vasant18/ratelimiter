.PHONY: test test-redis bench up down loadtest

test:
	go vet ./...
	go test -race ./...

# Runs the integration tests against a throwaway Redis container.
test-redis:
	docker run -d --rm --name ratelimiter-test-redis -p 56379:6379 redis:7-alpine
	sleep 1
	REDIS_ADDR=localhost:56379 go test -race -count=1 -run Integration ./redislimit/; \
		status=$$?; docker stop ratelimiter-test-redis >/dev/null; exit $$status

bench:
	go test -run=^$$ -bench=. -benchmem ./memory/

up:
	docker compose up --build -d

down:
	docker compose down

loadtest:
	go run ./cmd/loadtest -c 64 -d 10s -keys 50 -tier free -rate 10 -burst 10
