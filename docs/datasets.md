# Datasets

This page lists every recorded day that comes with WattPlane: what it is, where it was recorded, its source, its licence, and what was changed. It is for anyone who reads a replay's result or passes the image on.

The days are in `testdata/traces/` and in the image. Each day file carries its source and licence in its first lines, and Replay shows them. No source's own file is in the repository, and `sample-day.csv` is a made-up day for the tests. [simulator.md](simulator.md#the-format-of-a-day-file) has the format, and [console.md](console.md#upload-your-own-data) says how to bring your own day.

In every file a reading is a share of the source's peak, so a day can be replayed on a site of any size. Nothing is worked out between two readings, and a day with a gap in its source is left out.

## Solar days

A Solar + battery site replays these, from 14:00 of the first day.

### Australia

**What it is.** The output of one solar plant, not named, recorded every 4 seconds by the Australian Energy Market Operator (AEMO).

**Source.** "Solar Power Dataset (4 Seconds Observations)", Monash University, Zenodo, <https://doi.org/10.5281/zenodo.4656027>.

**Licence.** CC BY 4.0.

**What was changed.**

- Each reading is divided by the 99.9th percentile of the whole recording, 116.2 MW. A negative reading is 0, and one above that peak is 1.
- The runs of several days hold one row a minute, the mean of its readings.
- The clock of each day is placed by the sun: the recording has one start time and holes, so the middle of each day's output is set on solar noon, good to about ten minutes.
- The runs of 2020 come after seven holes. Their dates may be a day or two off.

| Day | Dates | File |
|---|---|---|
| Sunny day | 7 September 2019 | `aemo-solar-2019-09-07.csv` |
| Sunny day, then two weaker days | 7 September 2019, three times: days 2 and 3 at 54% and 45%, which are chosen | `aemo-solar-2019-09-07-three-days.csv` |
| Two typical days | 18 to 20 August 2019 | `aemo-solar-2019-08-18-2-days-recorded.csv` |
| Three typical days | 18 to 21 March 2020 | `aemo-solar-2020-03-18-3-days-recorded.csv` |
| Five typical days | 20 to 25 August 2019 | `aemo-solar-2019-08-20-5-days-recorded.csv` |
| Seven typical days | 16 to 23 March 2020 | `aemo-solar-2020-03-16-7-days-recorded.csv` |
| The two dullest days | 25 to 27 April 2020 | `aemo-solar-2020-04-25-2-days-recorded.csv` |
| The three dullest days | 24 to 27 April 2020 | `aemo-solar-2020-04-24-3-days-recorded.csv` |
| The five dullest days | 22 to 27 April 2020 | `aemo-solar-2020-04-22-5-days-recorded.csv` |
| The seven dullest days | 20 to 27 April 2020 | `aemo-solar-2020-04-20-7-days-recorded.csv` |

Picked by rule: the sunny day has the most energy of the days of September 2019 with at least two dips of cloud: 7.75 hours at full output. Of all the runs of a length, the typical one has its mean nearest the median, and the dullest has the lowest mean.

### Nordics

**What it is.** The measured output of the Finnish Meteorological Institute's own solar system in Helsinki, every minute. Its panels are tilted at 15 degrees.

**Source.** "PV production data with ancillary PV and meteorological data including solar radiation measurements from FMI's outdoor solar laboratories in Helsinki, Kuopio and Sodankylä (Finland)", version 4, <https://fmi.b2share.csc.fi/records/238fk-zyw57>. Cite Karhu, Lindfors, Wandji Nyamsi et al. 2026, Geoscience Data Journal 13(1), e70039, <https://doi.org/10.1002/gdj3.70039>.

**Licence.** CC BY.

**What was changed.**

- Each reading of the inverter's output is divided by the 99.9th percentile of all the minutes, 18,961 W.
- The times are moved from UTC to the clock `+02:00`, Finnish standard time, all year.
- A minute with no reading is 0: the inverter is off at night and under snow.
- A day the dataset marks as bad is left out, and so is one with over ten minutes of daylight in a row without a reading, unless the panels were under snow.

Days with snow on the panels are real and are kept, and Replay says which they are.

| Day | Dates | File |
|---|---|---|
| Three typical June days | 22 to 25 June 2017 | `fmi-helsinki-2017-06-22-3-days-recorded.csv` |
| The seven dullest June days | 16 to 23 June 2016 | `fmi-helsinki-2016-06-16-7-days-recorded.csv` |
| Three typical March days | 1 to 4 March 2019 | `fmi-helsinki-2019-03-01-3-days-recorded.csv` |
| Seven March days under snow | 6 to 13 March 2018 | `fmi-helsinki-2018-03-06-7-days-recorded.csv` |
| Three typical December days | 7 to 10 December 2017 | `fmi-helsinki-2017-12-07-3-days-recorded.csv` |
| Seven typical December days | 19 to 26 December 2016 | `fmi-helsinki-2016-12-19-7-days-recorded.csv` |

### Central Asia

**What it is.** Not a recording of a plant: the hourly output that PVGIS 5.3, the European Commission's Photovoltaic Geographical Information System, works out for a place from satellite and weather records of the dates. Real weather, calculated power, and the console says so.

**Source.** PVGIS 5.3 hourly data, radiation database PVGIS-ERA5, European Commission, Joint Research Centre, <https://re.jrc.ec.europa.eu/pvg_tools/en/#HR>. Asked for: 1 kW of panels with 14% of losses at the best tilt, for 2023.

**Licence.** "PVGIS © European Union, 2001-2026. Reproduction is authorised, provided the source is acknowledged, save where otherwise stated."

**What was changed.**

- The hours are moved from UTC to the place's clock: `+05:00` for Tashkent, `+06:00` for Almaty and Astana.
- Each hour is divided by the 99.9th percentile of the year's hours: 851 W for Tashkent, 912 W for Almaty and 926 W for Astana.

PVGIS puts no snow on the panels, and its weather is from a grid of 0.25 degrees.

| Place | Day | Dates | File |
|---|---|---|---|
| Tashkent, Uzbekistan | Three typical June days | 15 to 18 June 2023 | `pvgis-tashkent-2023-06-15-3-days-weather.csv` |
| Tashkent | The seven dullest June days | 18 to 25 June 2023 | `pvgis-tashkent-2023-06-18-7-days-weather.csv` |
| Tashkent | Three typical December days | 11 to 14 December 2023 | `pvgis-tashkent-2023-12-11-3-days-weather.csv` |
| Tashkent | The seven dullest December days | 8 to 15 December 2023 | `pvgis-tashkent-2023-12-08-7-days-weather.csv` |
| Almaty, Kazakhstan | Three typical June days | 2 to 5 June 2023 | `pvgis-almaty-2023-06-02-3-days-weather.csv` |
| Almaty | The seven dullest June days | 7 to 14 June 2023 | `pvgis-almaty-2023-06-07-7-days-weather.csv` |
| Almaty | Three typical December days | 4 to 7 December 2023 | `pvgis-almaty-2023-12-04-3-days-weather.csv` |
| Almaty | The seven dullest December days | 9 to 16 December 2023 | `pvgis-almaty-2023-12-09-7-days-weather.csv` |
| Astana, Kazakhstan | The seven dullest December days | 18 to 25 December 2023 | `pvgis-astana-2023-12-18-7-days-weather.csv` |

## Charger days

An EV charging site replays these, from midnight of the first day. Each source has three runs picked by rule: the weekday of median energy, the day with the most energy, and the week from a Monday of median energy.

### Apartment garage

**What it is.** The smart meter of one garage of apartment buildings in Norway, where residents charge their cars, hourly, from January 2019 to February 2020.

**Source.** Åse Lekang Sørensen (2021). Residential electric vehicle charging datasets from apartment buildings. Mendeley Data, version 2, <https://data.mendeley.com/datasets/jbks2rcwyj/2>. Described in Sørensen, Lindberg, Sartori and Andresen, Data in Brief 36, 2021, doi:10.1016/j.dib.2021.107105.

**Licence.** CC BY 4.0.

**What was changed.** Only the meter's column is read, none of the synthetic ones. Each hourly reading is divided by the recorded peak, 24 kW, with the kWh of an hour taken as kW. Days with a missing reading or a clock change are left out.

| Day | Dates | File |
|---|---|---|
| A typical weekday | Friday 7 June 2019 | `load-apartment-garage-2019-06-07-typical-weekday.csv` |
| The busiest day | Tuesday 8 October 2019 | `load-apartment-garage-2019-10-08-busiest-day.csv` |
| A typical week | 3 to 9 June 2019 | `load-apartment-garage-2019-06-03-typical-week.csv` |

[charging-site-numbers.md](charging-site-numbers.md) works the busiest day through by hand.

### Fast charging

**What it is.** The AC charging power of a public fast charging station in southwestern Switzerland, every minute.

**Source.** "Level 3 electric vehicle charging dataset", Distributed Electrical Systems Laboratory (DESL), EPFL, <https://github.com/DESL-EPFL/Level-3-EV-charging-dataset>.

**Licence.** MIT. "Copyright (c) 2025 Distributed Electrical Systems Laboratory (DESL), École Polytechnique Fédérale De Lausanne (EPFL)". [THIRD_PARTY.md](../THIRD_PARTY.md) has the notice.

**What was changed.** The two plugs are added minute by minute, and a minute with no vehicle is 0 W. Each minute is divided by the 99.9th percentile of the series, 165,984 W. The times are taken as Swiss local time, which the dataset does not state. A day counts only if it and its two neighbours have charging: the dataset cannot tell a day with no vehicle from a day not recorded.

| Day | Dates | File |
|---|---|---|
| A typical weekday | Monday 26 June 2023 | `load-charging-station-2023-06-26-typical-weekday.csv` |
| The busiest day | Thursday 13 October 2022 | `load-charging-station-2022-10-13-busiest-day.csv` |
| A typical week | 19 to 25 June 2023 | `load-charging-station-2023-06-19-typical-week.csv` |

## An office building

Three days are in the image that the console does not list, since an office is not a charger: `load-office-2017-07-10-typical-weekday.csv` (10 July 2017), `load-office-2016-12-13-busiest-day.csv` (13 December 2016) and `load-office-2016-05-30-typical-week.csv` (30 May to 5 June 2016). The simulator replays them by file name ([simulator.md](simulator.md#an-ev-charging-site)).

**What it is.** The electricity meter of one office of 7,838 m² in the central United States, hourly.

**Source.** "The Building Data Genome Project 2", Miller, Kathirgamanathan, Picchetti, Arjunan, Park, Nagy, Raftery, Hobson, Shi and Meggers, Zenodo, <https://doi.org/10.5281/zenodo.3887306>.

**Licence.** CC BY 4.0.

**What was changed.** The raw readings are divided by the 99.9th percentile of the series, 155,354 W, with the kWh of an hour taken as kW. The times are taken as local time, which the files do not state.
