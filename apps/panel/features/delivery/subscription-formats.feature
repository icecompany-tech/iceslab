# language: ru
Функция: Форматы подписки
  Клиент получает подписку в своём формате: список ссылок, YAML для Clash и
  Mihomo, JSON для sing-box и xray. В каждом формате есть хост юзера, тип ответа
  тот, который клиент ждёт, и заголовки с расходом и сроком (карточка
  subscription.md; ставка С1, срез 2).

  Предыстория:
    Допустим нода "de-1"
    И хост "de-1" профиля "xray" на ноде "de-1"
    И сквад "Базовый" профиля "xray" с хостом "de-1"
    И юзер "olga" в скваде "Базовый" с лимитом 10 ГБ
    И ноды на связи

  Сценарий: каждый формат отдаёт хост юзера в своём виде
    Тогда подписка "olga" отдаёт хост "de-1" в форматах:
      | запрос           | тип ответа       | признак формата | имя хоста в ответе |
      | ?format=plain    | text/plain       | vless://        | да                 |
      | ?format=raw      | text/plain       | vless://        | да                 |
      | ?format=clash    | text/yaml        | proxies:        | да                 |
      | ?format=mihomo   | text/yaml        | proxies:        | да                 |
      | ?format=stash    | text/yaml        | proxies:        | да                 |
      | ?format=singbox  | application/json | "outbounds"     | да                 |
      | ?format=xrayjson | application/json | "vnext"         | нет                |
      | /clash           | text/yaml        | proxies:        | да                 |
      | /singbox         | application/json | "outbounds"     | да                 |

  Сценарий: ответ несёт расход, лимит и срок для клиента
    Тогда в заголовке "Subscription-Userinfo" подписки "olga" есть "total=10737418240"
    И в заголовке "Profile-Update-Interval" подписки "olga" есть число

  Сценарий: браузеру подписка отвечает страницей
    Тогда подписка "olga" браузеру отвечает страницей
