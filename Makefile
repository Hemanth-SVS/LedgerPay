.PHONY: up down reset seed test bench demo mandate-demo chaos reconcile logs

up:
	docker compose up --build -d

down:
	docker compose down

reset:
	docker compose down -v

seed:
	docker compose --profile tools run --build --rm seed

test:
	docker compose --profile test run --rm integration-test

bench:
	python scripts/bench.py --base http://127.0.0.1:8080 --n 1000 --workers 32

demo:
	python scripts/e2e.py

mandate-demo:
	python scripts/smoke.py

chaos:
	python scripts/chaos.py --n 500 --workers 32

reconcile:
	docker compose --profile tools run --build --rm reconcile

logs:
	docker compose logs -f --tail=100
