# ДЗ 1: окружение, аргументы, версия Go

Программа печатает имя пользователя из переменной окружения (`USER`, на Windows `USERNAME`),
аргументы командной строки и версию Go (`runtime.Version()`).

Отдельный модуль `github.com/AndreyQuantum/golang-study-ms/hw1`, зависимостей нет.

```bash
cd hw1
go run . один два
go test ./...
```

Пример вывода:

```
user: alice
args: 2
  [0] один
  [1] два
go: go1.26.0
```
